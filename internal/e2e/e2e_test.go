//go:build e2e

// End-to-end tests: they build and boot the real server binary with the
// real ONNX models, then drive it over HTTP the way the UI does. The RTSP
// test additionally loops a photo through a local ffmpeg RTSP server, so
// the whole chain (ffmpeg pull → frame scan → engine → SSE) is covered.
//
// Required environment (see the ci workflow):
//   - FACE_RECOGNITION_MODELS: directory with the two ONNX models
//   - FACE_RECOGNITION_ORT_LIB: onnxruntime shared library
//   - ffmpeg on PATH
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	serverBin string
	sampleImg []byte
)

func TestMain(m *testing.M) {
	var err error
	serverBin, err = buildServer()
	if err != nil {
		fmt.Fprintf(os.Stderr, "building server: %v\n", err)
		os.Exit(1)
	}
	sampleImg, err = fetchSamplePhoto()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetching sample photo: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	os.Exit(code)
}

func buildServer() (string, error) {
	if cached := os.Getenv("FRS_SERVER_BIN"); cached != "" {
		return cached, nil
	}
	binary := filepath.Join(os.TempDir(), "face-recognition-server-e2e", "server")
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		return "", err
	}
	if _, err := os.Stat(binary); err == nil {
		return binary, nil
	}
	command := exec.Command("go", "build", "-o", binary, "./cmd/server")
	command.Dir = repoRoot()
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return "", err
	}
	return binary, nil
}

func repoRoot() string {
	if root := os.Getenv("FRS_REPO_ROOT"); root != "" {
		return root
	}
	return "."
}

func fetchSamplePhoto() ([]byte, error) {
	cache := filepath.Join(os.TempDir(), "face-recognition-server-testdata", "lena.jpg")
	if content, err := os.ReadFile(cache); err == nil && len(content) > 10_000 {
		return content, nil
	}
	response, err := http.Get("https://raw.githubusercontent.com/opencv/opencv/master/samples/data/lena.jpg")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sample photo HTTP %d", response.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, 10<<20))
	if err != nil {
		return nil, err
	}
	if len(content) < 10_000 {
		return nil, fmt.Errorf("sample photo suspiciously small: %d", len(content))
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(cache, content, 0o644); err != nil {
		return nil, err
	}
	return content, nil
}

// serverProcess is one running instance of the server binary.
type serverProcess struct {
	baseURL string
	command *exec.Cmd
	stderr  bytes.Buffer
	cookie  string
}

const e2eAdminPassword = "e2e-admin-pass"

func startServer(t *testing.T) *serverProcess {
	t.Helper()
	return startServerWithEnv(t)
}

// startServerWithEnv boots one server instance with extra environment
// variables, e.g. a stand-in screen lock command.
func startServerWithEnv(t *testing.T, extraEnv ...string) *serverProcess {
	t.Helper()
	port := freePort(t)
	dir := t.TempDir()
	command := exec.Command(serverBin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	env := append(os.Environ(),
		"FACE_RECOGNITION_ADDR=127.0.0.1:"+port,
		"FACE_RECOGNITION_DB="+filepath.Join(dir, "faces.sqlite3"),
		"FACE_RECOGNITION_ADMIN_PASSWORD="+e2eAdminPassword,
	)
	command.Env = append(env, extraEnv...)
	if err := command.Start(); err != nil {
		t.Fatalf("starting server: %v", err)
	}
	process := &serverProcess{
		baseURL: "http://127.0.0.1:" + port,
		command: command,
		stderr:  stderr,
	}
	t.Cleanup(func() {
		command.Process.Kill()
		command.Wait()
	})
	waitHealthy(t, process)
	loginServer(t, process)
	return process
}

// loginServer authenticates the bootstrap admin so management calls pass
// the session guard.
func loginServer(t *testing.T, process *serverProcess) {
	t.Helper()
	body := fmt.Sprintf(`{"username":"admin","password":%q}`, e2eAdminPassword)
	response, err := http.Post(process.baseURL+"/api/v1/auth/login",
		"application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("login request failed: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d: session auth blocks the e2e flow", response.StatusCode)
	}
	for _, cookie := range response.Cookies() {
		if cookie.Name == "frs_session" {
			process.cookie = cookie.Value
		}
	}
	if process.cookie == "" {
		t.Fatalf("login did not set the session cookie")
	}
}

func waitHealthy(t *testing.T, process *serverProcess) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(process.baseURL + "/healthz")
		if err == nil {
			raw, readErr := io.ReadAll(response.Body)
			response.Body.Close()
			var payload struct {
				Status string `json:"status"`
				Engine struct {
					Ready  bool   `json:"ready"`
					Reason string `json:"reason"`
				} `json:"engine"`
			}
			err = json.Unmarshal(raw, &payload)
			if err == nil && payload.Engine.Ready {
				return
			}
			if err == nil && payload.Status != "" && !payload.Engine.Ready {
				t.Fatalf("engine not ready (healthz: %s):\nserver stderr:\n%s",
					string(raw), process.stderr.String())
			}
			if readErr != nil {
				t.Fatalf("reading healthz: %v", readErr)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("server never became healthy:\n%s", process.stderr.String())
}

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	defer listener.Close()
	return fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
}

func postJSON(t *testing.T, server *serverProcess, method, path string, body any) (int, map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshaling: %v", err)
	}
	request, err := http.NewRequest(method, server.baseURL+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	attachSession(request, server)
	return doRequest(t, request)
}

func postFile(t *testing.T, server *serverProcess, path, field string, content []byte) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(field, "sample.jpg")
	if err != nil {
		t.Fatalf("creating form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("writing form file: %v", err)
	}
	writer.Close()
	request, err := http.NewRequest("POST", server.baseURL+path, &body)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	attachSession(request, server)
	return doRequest(t, request)
}

// attachSession carries the admin cookie on management calls.
func attachSession(request *http.Request, server *serverProcess) {
	if server.cookie != "" {
		request.AddCookie(&http.Cookie{Name: "frs_session", Value: server.cookie})
	}
}

func doRequest(t *testing.T, request *http.Request) (int, map[string]any) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("request %s failed: %v", request.URL, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	var payload map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decoding response %q: %v", string(raw), err)
		}
	}
	return response.StatusCode, payload
}

func TestE2EFacesFlow(t *testing.T) {
	server := startServer(t)

	status, employee := postJSON(t, server, "POST", "/api/v1/faces/employees",
		map[string]any{"employee_no": "E2E001", "name": "端到端员工"})
	if status != http.StatusCreated {
		t.Fatalf("create employee status = %d: %v", status, employee)
	}
	employeeID := int64(employee["id"].(float64))

	status, sample := postFile(t, server,
		fmt.Sprintf("/api/v1/faces/employees/%d/samples", employeeID),
		"file", sampleImg)
	if status != http.StatusCreated {
		t.Fatalf("sample upload status = %d: %v", status, sample)
	}
	if sample["model_version"] == "" || sample["has_image"] != true {
		t.Fatalf("unexpected sample payload: %v", sample)
	}

	status, recognition := postFile(t, server, "/api/v1/faces/recognize",
		"image", sampleImg)
	if status != http.StatusOK {
		t.Fatalf("recognize status = %d: %v", status, recognition)
	}
	faces := recognition["faces"].([]any)
	if len(faces) == 0 {
		t.Fatalf("no faces recognized: %v", recognition)
	}
	first := faces[0].(map[string]any)
	if first["recognition_status"] != "known" || first["name"] != "端到端员工" {
		t.Fatalf("expected known 端到端员工, got %v", first)
	}
	summary := recognition["summary"].(map[string]any)
	if summary["known"].(float64) != 1 {
		t.Fatalf("unexpected summary: %v", summary)
	}
}

func TestE2ERTSPRecognize(t *testing.T) {
	server := startServer(t)

	// enroll the sample face first so the live stream can be recognized
	status, employee := postJSON(t, server, "POST", "/api/v1/faces/employees",
		map[string]any{"employee_no": "E2E002", "name": "实时员工"})
	if status != http.StatusCreated {
		t.Fatalf("create employee status = %d: %v", status, employee)
	}
	employeeID := int64(employee["id"].(float64))
	if status, _ = postFile(t, server,
		fmt.Sprintf("/api/v1/faces/employees/%d/samples", employeeID),
		"file", sampleImg); status != http.StatusCreated {
		t.Fatalf("sample upload status = %d", status)
	}

	// a MediaMTX instance serves the looped photo as an H.264 RTSP stream;
	// ffmpeg listen-mode is unreliable and MJPEG-over-RTSP gets torn down,
	// so the test uses the same media gateway real deployments use
	mediamtx := findMediaMTX(t)
	rtspPort := freePort(t)
	// Windows reserved-port ranges can reject UDP binds; retry with fresh
	// ports until the RTSP listener actually opens
	var gateway *exec.Cmd
	var gatewayLog *syncBuffer
	var stream *exec.Cmd
	var streamErr *bytes.Buffer
	for attempt := 0; attempt < 10; attempt++ {
		candidateRTP := mustPort(t)
		candidateRTP -= candidateRTP % 2
		config := fmt.Sprintf("rtspAddress: 127.0.0.1:%s\nrtpAddress: 127.0.0.1:%d\n"+
			"rtcpAddress: 127.0.0.1:%d\nrtmp: no\nhls: no\nwebrtc: no\n"+
			"paths:\n  all:\n    source: publisher\n",
			rtspPort, candidateRTP, candidateRTP+1)
		configPath := filepath.Join(t.TempDir(), "mediamtx.yml")
		if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
			t.Fatalf("writing mediamtx config: %v", err)
		}
		candidate := exec.Command(mediamtx, configPath)
		candidateLog := &syncBuffer{}
		candidate.Stdout, candidate.Stderr = candidateLog, candidateLog
		if err := candidate.Start(); err != nil {
			t.Fatalf("starting mediamtx: %v", err)
		}
		if candidateLog.waitFor("RTSP] listener opened", 5*time.Second) {
			gateway, gatewayLog = candidate, candidateLog
			t.Cleanup(func() {
				gateway.Process.Kill()
				gateway.Wait()
			})
			break
		}
		candidate.Process.Kill()
		candidate.Wait()
	}
	if gateway == nil {
		t.Skip("mediamtx could not bind (UDP port ranges exhausted)")
	}

	stream = exec.Command("ffmpeg",
		"-loglevel", "warning",
		"-re", "-loop", "1", "-i", filepath.Join(os.TempDir(),
			"face-recognition-server-testdata", "lena.jpg"),
		"-vf", "fps=5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-preset", "ultrafast", "-tune", "zerolatency", "-g", "10",
		"-f", "rtsp", "-t", "600",
		"rtsp://127.0.0.1:"+rtspPort+"/e2e",
	)
	streamErr = &bytes.Buffer{}
	stream.Stderr = streamErr
	if err := stream.Start(); err != nil {
		t.Fatalf("starting rtsp push (ffmpeg installed?): %v", err)
	}
	t.Cleanup(func() {
		stream.Process.Kill()
		stream.Wait()
	})
	if !gatewayLog.waitFor("is publishing to path", 20*time.Second) {
		t.Fatalf("rtsp push never published; mediamtx:\n%s\nffmpeg:\n%s",
			gatewayLog.String(), streamErr.String())
	}

	status, _ = postJSON(t, server, "PUT", "/api/v1/rtsp/configuration",
		map[string]any{"url": "rtsp://127.0.0.1:" + rtspPort + "/e2e", "transport": "tcp"})
	if status != http.StatusOK {
		t.Fatalf("rtsp configuration status = %d", status)
	}

	status, session := postJSON(t, server, "POST", "/api/v1/rtsp/sessions", map[string]any{})
	if status != http.StatusCreated {
		t.Fatalf("session create status = %d: %v", status, session)
	}
	sessionID := session["session_id"].(string)
	t.Cleanup(func() {
		request, _ := http.NewRequest("DELETE", server.baseURL+"/api/v1/rtsp/sessions/"+sessionID, nil)
		attachSession(request, server)
		http.DefaultClient.Do(request)
	})

	recognized := waitForKnownFace(t, server,
		"/api/v1/rtsp/sessions/"+sessionID+"/events", 90*time.Second)
	if !recognized {
		t.Fatalf("live stream never produced a known face; mediamtx:\n%s\nffmpeg:\n%s",
			gatewayLog.String(), streamErr.String())
	}
}

// findMediaMTX resolves the mediamtx binary or skips the test.
func findMediaMTX(t *testing.T) string {
	t.Helper()
	if custom := os.Getenv("FRS_MEDIAMTX_BIN"); custom != "" {
		if _, err := os.Stat(custom); err == nil {
			return custom
		}
	}
	if path, err := exec.LookPath("mediamtx"); err == nil {
		return path
	}
	t.Skip("mediamtx not found; set FRS_MEDIAMTX_BIN or add it to PATH")
	return ""
}

// mustPort reserves a free port (numbers only; no listener kept).
func mustPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// syncBuffer is a mutex-guarded buffer that can be awaited for a pattern.
type syncBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

func (b *syncBuffer) waitFor(pattern string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(b.String(), pattern) {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return strings.Contains(b.String(), pattern)
}

// waitForKnownFace consumes the SSE feed until a frame reports a known face.
func waitForKnownFace(t *testing.T, server *serverProcess, path string, timeout time.Duration) bool {
	t.Helper()
	request, err := http.NewRequest("GET", server.baseURL+path, nil)
	if err != nil {
		t.Fatalf("building SSE request: %v", err)
	}
	attachSession(request, server)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	request = request.WithContext(ctx)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("opening SSE stream: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", response.StatusCode)
	}

	reader := bufio.NewReader(response.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return false
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(line[len("data: "):]), &payload); err != nil {
			continue
		}
		if payload["type"] != "frame" {
			continue
		}
		faces, ok := payload["faces"].([]any)
		if !ok {
			continue
		}
		for _, item := range faces {
			face, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if face["recognition_status"] == "known" {
				return true
			}
		}
	}
}

// TestE2EScreenGuardLocksForUnknownFace drives the whole guard chain on a
// camera-less machine: a still photo is replayed as the camera, the real
// engine recognizes the stranger, and the stand-in lock command is invoked.
func TestE2EScreenGuardLocksForUnknownFace(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "guard-locked")
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker)
	photo := writeSamplePhoto(t)

	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration",
		map[string]any{
			"enabled":            true,
			"source":             "image:" + photo,
			"lock_after_seconds": 1,
			"cooldown_seconds":   60,
		})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard = %d: %v", status, payload)
	}
	if !waitForPath(t, marker, 30*time.Second) {
		t.Fatalf("the guard never locked for an unknown face; status: %v", guardStatus(t, server))
	}

	// the lock command runs and the audit event is persisted right after it,
	// so the marker and the event are ordered but not atomic: poll briefly
	// instead of assuming the row is already visible
	var events []any
	var page map[string]any
	deadline := time.Now().Add(15 * time.Second)
	for {
		status, page = getJSON(t, server, "/api/v1/guard/events")
		if status != http.StatusOK {
			t.Fatalf("guard events = %d", status)
		}
		events, _ = page["data"].([]any)
		if len(events) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(events) == 0 {
		t.Fatalf("no guard event recorded: %v", page)
	}
	first, _ := events[0].(map[string]any)
	if first["kind"] != "lock" || first["reason"] != "unknown_face" {
		t.Fatalf("unexpected guard event: %v", first)
	}
	if first["unknown_count"].(float64) < 1 {
		t.Fatalf("the event must report the unknown face: %v", first)
	}

	// disabling stops the stream and persists
	status, _ = postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("disabling the guard = %d", status)
	}
	status, current := getJSON(t, server, "/api/v1/guard/status")
	if status != http.StatusOK || current["running"] != false || current["enabled"] != false {
		t.Fatalf("guard must be disabled after the update: %v", current)
	}
}

// TestE2EScreenGuardTrustsAnEnrolledFace proves the guard stays quiet when
// the enrolled owner is the only person in front of the camera.
func TestE2EScreenGuardTrustsAnEnrolledFace(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "guard-locked")
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker)
	photo := writeSamplePhoto(t)

	status, employee := postJSON(t, server, "POST", "/api/v1/faces/employees",
		map[string]any{"employee_no": "E2E-GUARD", "name": "守护员工"})
	if status != http.StatusCreated {
		t.Fatalf("create employee = %d: %v", status, employee)
	}
	employeeID := int64(employee["id"].(float64))
	if status, _ = postFile(t, server,
		fmt.Sprintf("/api/v1/faces/employees/%d/samples", employeeID),
		"file", sampleImg); status != http.StatusCreated {
		t.Fatalf("sample upload = %d", status)
	}

	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration",
		map[string]any{
			"enabled":            true,
			"source":             "image:" + photo,
			"lock_after_seconds": 1,
			"cooldown_seconds":   60,
		})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard = %d: %v", status, payload)
	}

	// give the guard several analysis cycles; a known face must never arm it
	time.Sleep(8 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("the guard locked although the enrolled owner was in frame; status: %v",
			guardStatus(t, server))
	}
	status, page := getJSON(t, server, "/api/v1/guard/events")
	if status != http.StatusOK {
		t.Fatalf("guard events = %d", status)
	}
	if total, ok := page["total"].(float64); ok && total != 0 {
		t.Fatalf("no guard events expected for a trusted face, got %v", page)
	}
}

// writeSamplePhoto materializes the shared sample photo as a camera stand-in.
func writeSamplePhoto(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "camera-still.jpg")
	if err := os.WriteFile(path, sampleImg, 0o600); err != nil {
		t.Fatalf("writing still photo: %v", err)
	}
	return path
}

// guardStatus fetches the guard state for failure messages.
func guardStatus(t *testing.T, server *serverProcess) map[string]any {
	t.Helper()
	status, payload := getJSON(t, server, "/api/v1/guard/status")
	if status != http.StatusOK {
		return map[string]any{"http_status": status}
	}
	return payload
}

func getJSON(t *testing.T, server *serverProcess, path string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest("GET", server.baseURL+path, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	attachSession(request, server)
	return doRequest(t, request)
}

// waitForPath reports whether path appeared within the timeout.
func waitForPath(t *testing.T, path string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// TestE2EServerCameraLoginClassification verifies the login page can tell
// when the server camera cannot serve frames: a still-picture self-test
// source must be advertised as unavailable and refused, with actionable copy.
func TestE2EServerCameraLoginClassification(t *testing.T) {
	server := startServer(t)

	status, camera := getJSON(t, server, "/api/v1/auth/camera")
	if status != http.StatusOK {
		t.Fatalf("camera status = %d", status)
	}
	if camera["allowed"] != true {
		t.Fatalf("the loopback e2e client must be allowed: %v", camera)
	}
	if _, ok := camera["available"].(bool); !ok {
		t.Fatalf("camera status needs an availability flag: %v", camera)
	}
	if camera["liveness_enabled"] != false {
		t.Fatalf("liveness should be off by default: %v", camera)
	}

	// a self-test still picture is not a camera: server-camera login must be
	// refused and the UI falls back to the browser camera
	photo := writeSamplePhoto(t)
	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration",
		map[string]any{
			"enabled":            true,
			"source":             "image:" + photo,
			"lock_after_seconds": 60,
			"cooldown_seconds":   60,
		})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard = %d: %v", status, payload)
	}
	t.Cleanup(func() {
		postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})

	status, camera = getJSON(t, server, "/api/v1/auth/camera")
	if status != http.StatusOK {
		t.Fatalf("camera status after enable = %d", status)
	}
	if camera["available"] != false {
		t.Fatalf("a self-test source must not offer server-camera login: %v", camera)
	}
	if kind, _ := camera["source_kind"].(string); kind != "image" {
		t.Fatalf("source kind = %v, want image", camera["source_kind"])
	}
	if reason, _ := camera["reason"].(string); reason == "" {
		t.Fatalf("unavailable camera needs a reason: %v", camera)
	}

	status, reject := postJSON(t, server, "POST", "/api/v1/auth/face-login/capture", map[string]any{})
	if status != http.StatusConflict {
		t.Fatalf("capture on a self-test source = %d: %v", status, reject)
	}
	if detail, _ := reject["detail"].(string); detail == "" {
		t.Fatalf("rejection needs a user-facing detail: %v", reject)
	}

	status, _ = getJSON(t, server, "/api/v1/auth/camera/frame")
	if status != http.StatusConflict {
		t.Fatalf("preview on a self-test source = %d", status)
	}
}

// TestE2EScreenGuardAllowlist verifies the trust allowlist end to end: an
// employee outside the list is a stranger and arms the "no trusted person"
// trigger, while a selected employee keeps the screen unlocked.
func TestE2EScreenGuardAllowlist(t *testing.T) {
	// phase 1: the camera sees the enrolled employee, but the allowlist names
	// somebody else, so nobody trusted is in view -> lock
	marker := filepath.Join(t.TempDir(), "locked-untrusted")
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker)
	t.Cleanup(func() {
		postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})
	photo := writeSamplePhoto(t)
	if _, err := createEmployeeWithSample(t, server, "E2E-TRUSTED", "受信员工"); err != nil {
		t.Fatalf("enrolling the trusted employee: %v", err)
	}
	outsiderID := createEmployeeOnly(t, server, "E2E-OUTSIDER", "清单外员工")

	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled":              true,
		"source":               "image:" + photo,
		"lock_after_seconds":   1,
		"cooldown_seconds":     60,
		"trigger":              "no_known_face",
		"trust_mode":           "allowlist",
		"trusted_employee_ids": []any{float64(outsiderID)},
	})
	if status != http.StatusOK {
		t.Fatalf("allowlist configuration = %d: %v", status, payload)
	}
	if !waitForPath(t, marker, 30*time.Second) {
		t.Fatalf("an employee outside the allowlist must be treated as a stranger; status: %v",
			guardStatus(t, server))
	}

	// phase 2: fresh server, the allowlist contains the enrolled employee, so
	// a trusted person is in view and the guard stays quiet
	marker2 := filepath.Join(t.TempDir(), "locked-trusted")
	server2 := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker2)
	t.Cleanup(func() {
		postJSON(t, server2, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})
	photo2 := writeSamplePhoto(t)
	trustedID, err := createEmployeeWithSample(t, server2, "E2E-TRUSTED2", "受信员工2")
	if err != nil {
		t.Fatalf("enrolling the trusted employee: %v", err)
	}
	status, payload = postJSON(t, server2, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled":              true,
		"source":               "image:" + photo2,
		"lock_after_seconds":   1,
		"cooldown_seconds":     60,
		"trigger":              "no_known_face",
		"trust_mode":           "allowlist",
		"trusted_employee_ids": []any{float64(trustedID)},
	})
	if status != http.StatusOK {
		t.Fatalf("allowlist configuration = %d: %v", status, payload)
	}
	time.Sleep(8 * time.Second)
	if _, statErr := os.Stat(marker2); statErr == nil {
		t.Fatalf("the allowlisted employee must keep the screen unlocked; status: %v",
			guardStatus(t, server2))
	}
	status, page := getJSON(t, server2, "/api/v1/guard/events")
	if status != http.StatusOK {
		t.Fatalf("guard events = %d", status)
	}
	if total, ok := page["total"].(float64); ok && total != 0 {
		t.Fatalf("no guard events expected while a trusted employee is in view: %v", page)
	}
}

// createEmployeeWithSample creates an employee and enrolls the shared sample
// photo under it.
func createEmployeeWithSample(t *testing.T, server *serverProcess, employeeNo, name string) (int64, error) {
	t.Helper()
	status, employee := postJSON(t, server, "POST", "/api/v1/faces/employees",
		map[string]any{"employee_no": employeeNo, "name": name})
	if status != http.StatusCreated {
		return 0, fmt.Errorf("create employee %s = %d: %v", employeeNo, status, employee)
	}
	id := int64(employee["id"].(float64))
	status, sample := postFile(t, server,
		fmt.Sprintf("/api/v1/faces/employees/%d/samples", id), "file", sampleImg)
	if status != http.StatusCreated {
		return 0, fmt.Errorf("sample upload for %s = %d: %v", employeeNo, status, sample)
	}
	return id, nil
}

// createEmployeeOnly creates an employee without any face sample.
func createEmployeeOnly(t *testing.T, server *serverProcess, employeeNo, name string) int64 {
	t.Helper()
	status, employee := postJSON(t, server, "POST", "/api/v1/faces/employees",
		map[string]any{"employee_no": employeeNo, "name": name})
	if status != http.StatusCreated {
		t.Fatalf("create employee %s = %d: %v", employeeNo, status, employee)
	}
	return int64(employee["id"].(float64))
}

// TestE2EScreenGuardWakesForTrustedFace verifies the wake-on-trusted policy:
// the guard locks for a stranger, then the person is enrolled (the camera now
// sees a trusted face) and the guard must wake the locked display.
func TestE2EScreenGuardWakesForTrustedFace(t *testing.T) {
	lockMarker := filepath.Join(t.TempDir(), "locked")
	wakeMarker := filepath.Join(t.TempDir(), "woke")
	server := startServerWithEnv(t,
		"FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+lockMarker,
		"FACE_RECOGNITION_WAKE_COMMAND=printf woke > "+wakeMarker,
	)
	t.Cleanup(func() {
		postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})
	photo := writeSamplePhoto(t)
	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled":               true,
		"source":                "image:" + photo,
		"lock_after_seconds":    1,
		"cooldown_seconds":      60,
		"trigger":               "unknown_face",
		"wake_on_trusted":       true,
		"wake_delay_seconds":    1,
		"wake_cooldown_seconds": 5,
	})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard with wake = %d: %v", status, payload)
	}
	if !waitForPath(t, lockMarker, 30*time.Second) {
		t.Fatalf("the unknown face must lock the screen; status: %v", guardStatus(t, server))
	}

	// enroll the person in front of the camera: the guard must now wake the
	// locked display instead of staying dark
	if _, err := createEmployeeWithSample(t, server, "E2E-WAKE", "受信员工"); err != nil {
		t.Fatalf("enrolling the trusted employee: %v", err)
	}
	if !waitForPath(t, wakeMarker, 30*time.Second) {
		t.Fatalf("the trusted face must wake the display; status: %v", guardStatus(t, server))
	}

	status, page := getJSON(t, server, "/api/v1/guard/events")
	if status != http.StatusOK {
		t.Fatalf("guard events = %d", status)
	}
	found := false
	for _, item := range page["data"].([]any) {
		event, ok := item.(map[string]any)
		if ok && event["kind"] == "wake" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a wake must be audited: %v", page)
	}
}

// TestE2EScreenGuardEyesOpen verifies the resting-eyes policy: an enrolled
// employee with open eyes keeps the guard quiet while the policy is on.
func TestE2EScreenGuardEyesOpen(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "locked")
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker)
	t.Cleanup(func() {
		postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})
	photo := writeSamplePhoto(t)
	if _, err := createEmployeeWithSample(t, server, "E2E-EYES", "受信员工"); err != nil {
		t.Fatalf("enrolling the trusted employee: %v", err)
	}
	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled":            true,
		"source":             "image:" + photo,
		"lock_after_seconds": 1,
		"cooldown_seconds":   60,
		"trigger":            "no_known_face",
		"require_eyes_open":  true,
	})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard with eyes-open policy = %d: %v", status, payload)
	}
	time.Sleep(8 * time.Second)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatalf("open eyes must keep the screen unlocked; status: %v", guardStatus(t, server))
	}
	status, guardPage := getJSON(t, server, "/api/v1/guard/status")
	if status != http.StatusOK {
		t.Fatalf("guard status = %d", status)
	}
	if guardPage["eyes_open_supported"] != true {
		t.Fatalf("the e2e engine must expose eye support: %v", guardPage)
	}
	if guardPage["known_faces"].(float64) < 1 {
		t.Fatalf("the enrolled employee must be recognised with open eyes: %v", guardPage)
	}
}

func TestE2EGuardSessionPreview(t *testing.T) {
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=echo mock-lock")
	if _, err := createEmployeeWithSample(t, server, "REID", "测试用户"); err != nil {
		t.Fatal(err)
	}
	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled": true, "source": "image:" + writeSamplePhoto(t), "trigger": "no_known_face", "person_detection": true, "person_reid": true, "wake_on_trusted": false,
	})
	if status != http.StatusOK {
		t.Fatal(status, payload)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		s := guardStatus(t, server)
		if score, ok := s["reid_similarity"].(float64); ok && score > 0.99 && s["session_active"] == true && s["gallery_size"] == float64(1) {
			id, ok := s["analysis_id"].(string)
			if !ok || id == "" || s["decision_reason"] == "" {
				t.Fatal(s)
			}
			for key, want := range map[string]int{id: 200, "expired": 404} {
				req, err := http.NewRequest("GET", server.baseURL+"/api/v1/guard/frame?analysis_id="+key, nil)
				if err != nil {
					t.Fatal(err)
				}
				attachSession(req, server)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != want || (want == 200 && res.Header.Get("Content-Type") != "image/jpeg") {
					t.Fatalf("frame %s: %s", key, res.Status)
				}
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("no historical ReID comparison: %v", guardStatus(t, server))
}

// TestE2EScreenGuardPresenceDelaysLock verifies the presence-aware absence
// delay: a stranger (a face, but nobody trusted) keeps the screen unlocked
// for present_multiplier × lock_after_seconds instead of the base delay.
func TestE2EScreenGuardPresenceDelaysLock(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "locked-presence")
	server := startServerWithEnv(t, "FACE_RECOGNITION_LOCK_COMMAND=printf locked > "+marker)
	t.Cleanup(func() {
		postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{"enabled": false})
	})
	photo := writeSamplePhoto(t)
	// an employee without an enrolled face: the sample photo is a stranger
	createEmployeeOnly(t, server, "E2E-NOFACE", "无人脸员工")
	status, payload := postJSON(t, server, "PUT", "/api/v1/guard/configuration", map[string]any{
		"enabled":               true,
		"source":                "image:" + photo,
		"lock_after_seconds":    2,
		"cooldown_seconds":      60,
		"trigger":               "no_known_face",
		"present_multiplier":    3,
		"trusted_grace_seconds": 0,
	})
	if status != http.StatusOK {
		t.Fatalf("enabling the guard with presence-aware delay = %d: %v", status, payload)
	}
	// base delay is 2 s; 3.5 s would already be locked without the extension
	time.Sleep(3500 * time.Millisecond)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatalf("a stranger still in view must not lock at the base delay; status: %v",
			guardStatus(t, server))
	}
	if !waitForPath(t, marker, 15*time.Second) {
		t.Fatalf("the extended delay must eventually lock; status: %v", guardStatus(t, server))
	}
}
