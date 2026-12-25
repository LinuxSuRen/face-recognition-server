//go:build cgo

package onnxrt

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	ort "github.com/yalue/onnxruntime_go"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// LibraryPathEnv names the environment variable pointing at the onnxruntime
// shared library. The wrapper needs a version matching its bundled C headers
// (1.31.0 at the time of writing).
const LibraryPathEnv = "FACE_RECOGNITION_ORT_LIB"

var envOnce sync.Once

var envErr error

func init() {
	engine.RegisterBackend(New)
}

// initializeEnvironment loads the shared library exactly once. The library
// path comes from LibraryPathEnv, falling back to the candidates discovered by
// resolveLibraryPath; the error names every path that was tried so a missing
// file is never mistaken for a version mismatch.
func initializeEnvironment() error {
	envOnce.Do(func() {
		libPath, searched := resolveLibraryPath()
		ort.SetSharedLibraryPath(libPath)
		if err := ort.InitializeEnvironment(ort.WithLogLevelWarning()); err != nil {
			envErr = fmt.Errorf(
				"initializing onnxruntime: %w（未找到可用的 onnxruntime 共享库；已尝试：%s。执行 make ort 下载匹配版本，或用 %s 指定共享库路径）",
				err, strings.Join(searched, ", "), LibraryPathEnv)
		}
	})
	return envErr
}

// libraryNameFor returns the platform shared library file name.
func libraryNameFor(goos string) string {
	switch goos {
	case "darwin":
		return "libonnxruntime.dylib"
	case "windows":
		return "onnxruntime.dll"
	default:
		return "libonnxruntime.so"
	}
}

// libraryCandidates lists the paths tried when LibraryPathEnv is unset, most
// specific first: a vendored copy next to the binary, ./onnxruntime-lib (what
// `make ort` links), every third_party/onnxruntime-*/lib archive, the usual
// system directories and finally the bare name so the dynamic loader's own
// search still applies.
func libraryCandidates(goos, executableDir, workingDir string) []string {
	name := libraryNameFor(goos)
	dirs := make([]string, 0, 8)
	if executableDir != "" {
		dirs = append(dirs, filepath.Join(executableDir, "onnxruntime-lib"))
	}
	if workingDir != "" {
		dirs = append(dirs, filepath.Join(workingDir, "onnxruntime-lib"))
	}
	for _, root := range []string{workingDir, executableDir} {
		if root == "" {
			continue
		}
		matches, err := filepath.Glob(filepath.Join(root, "third_party", "onnxruntime-*", "lib"))
		if err != nil {
			continue
		}
		dirs = append(dirs, matches...)
	}
	switch goos {
	case "darwin":
		dirs = append(dirs, "/opt/homebrew/lib", "/usr/local/lib", "/opt/local/lib")
	case "windows":
		// no conventional install directory; the env override is the way
	default:
		dirs = append(dirs, "/usr/lib", "/usr/local/lib",
			"/usr/lib/x86_64-linux-gnu", "/usr/lib/aarch64-linux-gnu")
	}
	candidates := make([]string, 0, len(dirs)+1)
	for _, dir := range dirs {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	return append(candidates, name)
}

// resolveLibraryPath returns the library path to load plus the candidate list
// used for diagnostics. The env override always wins.
func resolveLibraryPath() (string, []string) {
	if configured := strings.TrimSpace(os.Getenv(LibraryPathEnv)); configured != "" {
		return configured, []string{configured}
	}
	workingDir, _ := os.Getwd()
	executableDir := ""
	if executable, err := os.Executable(); err == nil {
		executableDir = filepath.Dir(executable)
	}
	candidates := libraryCandidates(runtime.GOOS, executableDir, workingDir)
	if found := firstExisting(candidates); found != "" {
		return found, candidates
	}
	// last resort: let the platform loader search its own paths
	return libraryNameFor(runtime.GOOS), candidates
}

// firstExisting returns the first regular file among candidates, or "".
func firstExisting(candidates []string) string {
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

// ortEngine implements engine.Engine with two ONNX sessions.
type ortEngine struct {
	opts engine.Options

	detectorMu          sync.Mutex
	detector            *ort.DynamicAdvancedSession
	detectorInput       *ort.Tensor[float32]
	detectorInputWidth  int
	detectorInputHeight int
	detectorOutputs     []string

	recognizerMu    sync.Mutex
	recognizer      *ort.DynamicAdvancedSession
	recognizerInput *ort.Tensor[float32]

	// eyeMu guards the optional open/closed eye classifier; nil means the
	// models directory has no eye model and eye state stays unknown.
	eyeMu      sync.Mutex
	eyeSession *ort.DynamicAdvancedSession
	eyeInput   *ort.Tensor[float32]

	// person is the optional whole-body detector; nil means the models
	// directory has no person model.
	person *personDetector
	// reid is the optional re-identification embedder; nil means the models
	// directory has no reid model.
	reid *personReid

	modelVersion string
}

// New builds the engine from the YuNet and SFace ONNX files. Options arrive
// already defaulted from engine.New.
func New(opts engine.Options) (engine.Engine, error) {
	// fail with classified errors before touching onnxruntime so callers
	// can tell missing models from library problems
	for _, path := range []struct {
		file  string
		label string
	}{
		{opts.DetectorPath, "YuNet detector model"},
		{opts.RecognizerPath, "SFace recognizer model"},
	} {
		if info, err := os.Stat(path.file); err != nil || info.IsDir() {
			return nil, fmt.Errorf("%s not found at %s: %w", path.label, path.file, os.ErrNotExist)
		}
	}
	if err := initializeEnvironment(); err != nil {
		return nil, err
	}

	detectorInputName, detectorOutputNames, err := inputAndOutputNames(opts.DetectorPath)
	if err != nil {
		return nil, err
	}
	// static-input exports (opencv_zoo 2023mar: 640x640) must be fed the
	// exact tensor shape; the pipeline then maps coordinates back per axis
	if inputs, _, infoErr := ort.GetInputOutputInfo(opts.DetectorPath); infoErr == nil && len(inputs) > 0 {
		if dims := inputs[0].Dimensions; len(dims) == 4 && dims[2] > 0 && dims[3] > 0 {
			opts.DetectorFixedHeight = int(dims[2])
			opts.DetectorFixedWidth = int(dims[3])
		}
	}
	detector, err := ort.NewDynamicAdvancedSession(opts.DetectorPath,
		[]string{detectorInputName}, detectorOutputNames, nil)
	if err != nil {
		return nil, fmt.Errorf("loading YuNet model %s: %w", opts.DetectorPath, err)
	}

	recognizerInputName, recognizerOutputName, err := firstInputOutputNames(opts.RecognizerPath)
	if err != nil {
		detector.Destroy()
		return nil, err
	}
	recognizer, err := ort.NewDynamicAdvancedSession(opts.RecognizerPath,
		[]string{recognizerInputName}, []string{recognizerOutputName}, nil)
	if err != nil {
		detector.Destroy()
		return nil, fmt.Errorf("loading SFace model %s: %w", opts.RecognizerPath, err)
	}

	recognizerInput, err := ort.NewTensor[float32](
		ort.NewShape(1, 3, engine.SFaceSize, engine.SFaceSize),
		make([]float32, 3*engine.SFaceSize*engine.SFaceSize))
	if err != nil {
		detector.Destroy()
		recognizer.Destroy()
		return nil, fmt.Errorf("creating SFace input tensor: %w", err)
	}

	var eyeSession *ort.DynamicAdvancedSession
	var eyeInput *ort.Tensor[float32]
	if opts.EyeStatePath != "" {
		if info, statErr := os.Stat(opts.EyeStatePath); statErr == nil && !info.IsDir() {
			eyeSession, eyeInput, err = loadEyeStateSession(opts.EyeStatePath)
			if err != nil {
				detector.Destroy()
				recognizer.Destroy()
				recognizerInput.Destroy()
				return nil, err
			}
		}
	}

	var person *personDetector
	if opts.PersonDetectorPath != "" {
		if info, statErr := os.Stat(opts.PersonDetectorPath); statErr == nil && !info.IsDir() {
			person, err = loadPersonDetector(opts.PersonDetectorPath)
			if err != nil {
				detector.Destroy()
				recognizer.Destroy()
				recognizerInput.Destroy()
				if eyeInput != nil {
					eyeInput.Destroy()
				}
				if eyeSession != nil {
					eyeSession.Destroy()
				}
				return nil, err
			}
		}
	}

	var reid *personReid
	if opts.PersonReidPath != "" {
		if info, statErr := os.Stat(opts.PersonReidPath); statErr == nil && !info.IsDir() {
			reid, err = loadPersonReid(opts.PersonReidPath)
			if err != nil {
				detector.Destroy()
				recognizer.Destroy()
				recognizerInput.Destroy()
				if eyeInput != nil {
					eyeInput.Destroy()
				}
				if eyeSession != nil {
					eyeSession.Destroy()
				}
				if person != nil {
					person.close()
				}
				return nil, err
			}
		}
	}

	return &ortEngine{
		opts:            opts,
		detector:        detector,
		detectorInput:   nil,
		detectorOutputs: detectorOutputNames,
		recognizer:      recognizer,
		recognizerInput: recognizerInput,
		eyeSession:      eyeSession,
		eyeInput:        eyeInput,
		person:          person,
		reid:            reid,
		modelVersion:    modelVersion(opts.RecognizerPath),
	}, nil
}

// Extract runs the shared pipeline with the two ONNX sessions and, when the
// eye classifier is loaded, annotates every accepted face with its eye state.
func (e *ortEngine) Extract(img *engine.Image) ([]engine.ExtractedFace, error) {
	faces, err := engine.ExtractWith(img, e.opts, e.detect, e.embed)
	if err != nil {
		return nil, err
	}
	if e.eyeSession != nil {
		e.annotateEyes(img, faces)
	}
	return faces, nil
}

// EyesOpenSupported reports whether the eye-state classifier is loaded.
func (e *ortEngine) EyesOpenSupported() bool {
	return e.eyeSession != nil
}

// PersonDetectionSupported reports whether the whole-body detector is loaded.
func (e *ortEngine) PersonDetectionSupported() bool {
	return e.person != nil
}

// DetectPersons returns whole-body boxes, largest first.
func (e *ortEngine) DetectPersons(img *engine.Image) ([]engine.PersonBox, error) {
	if e.person == nil {
		return nil, engine.ErrEngineUnavailable
	}
	return e.person.detectPersons(img)
}

// PersonReidSupported reports whether the re-identification model is loaded.
func (e *ortEngine) PersonReidSupported() bool {
	if e.reid == nil {
		return false
	}
	e.reid.mu.Lock()
	defer e.reid.mu.Unlock()
	return e.reid.onnx != nil
}

// EmbedPerson returns the appearance embedding of a whole-body crop.
func (e *ortEngine) EmbedPerson(img *engine.Image, box engine.PersonBox) ([]float32, error) {
	if e.reid == nil {
		return nil, engine.ErrEngineUnavailable
	}
	return e.reid.embed(img, box)
}

// ModelVersion identifies the recognizer weights: file name plus a short
// content hash, matching the reference pipeline's scheme.
func (e *ortEngine) ModelVersion() string {
	return e.modelVersion
}

// Close releases the sessions and cached tensors.
func (e *ortEngine) Close() error {
	e.detectorMu.Lock()
	if e.detectorInput != nil {
		e.detectorInput.Destroy()
		e.detectorInput = nil
	}
	e.detectorMu.Unlock()
	e.recognizerMu.Lock()
	e.recognizerInput.Destroy()
	e.recognizerMu.Unlock()
	errs := []error{e.detector.Destroy(), e.recognizer.Destroy()}
	e.eyeMu.Lock()
	if e.eyeInput != nil {
		e.eyeInput.Destroy()
	}
	if e.eyeSession != nil {
		errs = append(errs, e.eyeSession.Destroy())
	}
	e.eyeMu.Unlock()
	if e.person != nil {
		errs = append(errs, e.person.close())
	}
	if e.reid != nil {
		errs = append(errs, e.reid.close())
	}
	return errors.Join(errs...)
}

// detect feeds a RGB NCHW tensor through YuNet and returns the raw
// multi-head output mapped by output name.
func (e *ortEngine) detect(input []float32, width, height int) (*engine.YuNetHeads, error) {
	e.detectorMu.Lock()
	defer e.detectorMu.Unlock()

	if e.detectorInput == nil || e.detectorInputWidth != width || e.detectorInputHeight != height {
		if e.detectorInput != nil {
			e.detectorInput.Destroy()
		}
		tensor, err := ort.NewTensor[float32](
			ort.NewShape(1, 3, int64(height), int64(width)), input)
		if err != nil {
			e.detectorInput = nil
			return nil, fmt.Errorf("creating YuNet input tensor: %w", err)
		}
		e.detectorInput = tensor
		e.detectorInputWidth = width
		e.detectorInputHeight = height
	} else {
		copy(e.detectorInput.GetData(), input)
	}

	outputs := make([]ort.Value, len(e.detectorOutputs))
	if err := e.detector.Run([]ort.Value{e.detectorInput}, outputs); err != nil {
		return nil, fmt.Errorf("running YuNet: %w", err)
	}

	heads := engine.NewYuNetHeads()
	for index, output := range outputs {
		if output == nil {
			continue
		}
		tensor, ok := output.(*ort.Tensor[float32])
		if !ok {
			output.Destroy()
			return nil, fmt.Errorf("unexpected YuNet output type %T", output)
		}
		applyHeadOutput(heads, e.detectorOutputs[index], tensor.GetData())
		output.Destroy()
	}
	return heads, nil
}

// applyHeadOutput routes one raw tensor into the heads by its name
// (cls_8 / obj_16 / bbox_32 / kps_8 ...).
func applyHeadOutput(heads *engine.YuNetHeads, name string, data []float32) {
	kind, stride, ok := splitHeadName(name)
	if !ok {
		return
	}
	values := make([]float32, len(data))
	copy(values, data)
	switch kind {
	case "cls":
		heads.Cls[stride] = values
	case "obj":
		heads.Obj[stride] = values
	case "bbox":
		heads.Bbox[stride] = values
	case "kps":
		heads.Kps[stride] = values
	}
}

// splitHeadName parses names like "cls_8" into the head kind and stride.
func splitHeadName(name string) (string, int, bool) {
	for _, stride := range []int{8, 16, 32} {
		for _, kind := range []string{"cls", "obj", "bbox", "kps"} {
			if name == kind+"_"+fmt.Sprint(stride) {
				return kind, stride, true
			}
		}
	}
	return "", 0, false
}

// embed feeds an aligned 112x112 tensor through SFace and returns the raw
// embedding.
func (e *ortEngine) embed(input []float32) ([]float32, error) {
	e.recognizerMu.Lock()
	defer e.recognizerMu.Unlock()

	copy(e.recognizerInput.GetData(), input)
	outputs := []ort.Value{nil}
	if err := e.recognizer.Run([]ort.Value{e.recognizerInput}, outputs); err != nil {
		return nil, fmt.Errorf("running SFace: %w", err)
	}
	output := outputs[0]
	defer output.Destroy()

	tensor, ok := output.(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("unexpected SFace output type %T", output)
	}
	data := tensor.GetData()
	out := make([]float32, len(data))
	copy(out, data)
	return out, nil
}

// firstInputOutputNames reads the model's first input and output names so
// the adapter does not hardcode them.
func firstInputOutputNames(modelPath string) (string, string, error) {
	inputs, outputs, err := ort.GetInputOutputInfo(modelPath)
	if err != nil {
		return "", "", fmt.Errorf("reading model io info %s: %w", modelPath, err)
	}
	if len(inputs) == 0 || len(outputs) == 0 {
		return "", "", fmt.Errorf("model %s has no inputs or no outputs", modelPath)
	}
	return inputs[0].Name, outputs[0].Name, nil
}

// inputAndOutputNames returns the first input and every output name (YuNet
// exposes twelve raw heads: cls/obj/bbox/kps for strides 8/16/32).
func inputAndOutputNames(modelPath string) (string, []string, error) {
	inputs, outputs, err := ort.GetInputOutputInfo(modelPath)
	if err != nil {
		return "", nil, fmt.Errorf("reading model io info %s: %w", modelPath, err)
	}
	if len(inputs) == 0 || len(outputs) == 0 {
		return "", nil, fmt.Errorf("model %s has no inputs or no outputs", modelPath)
	}
	names := make([]string, 0, len(outputs))
	for _, output := range outputs {
		names = append(names, output.Name)
	}
	return inputs[0].Name, names, nil
}

func modelVersion(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return path
	}
	sum := sha256.Sum256(content)
	return fmt.Sprintf("%s:%x", filepath.Base(path), sum[:6])
}
