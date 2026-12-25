//go:build cgo && integration

package onnxrt

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
)

// TestIntegrationEyeStateOnRealFace verifies the optional eye-state model on
// the classic OpenCV sample photo (eyes open).
func TestIntegrationEyeStateOnRealFace(t *testing.T) {
	modelsDir := os.Getenv("FACE_RECOGNITION_MODELS")
	if modelsDir == "" {
		modelsDir = "models"
	}
	detector := filepath.Join(modelsDir, "face_detection_yunet.onnx")
	recognizerModel := filepath.Join(modelsDir, "face_recognition_sface.onnx")
	eyeState := filepath.Join(modelsDir, "open_closed_eye.onnx")
	for _, path := range []string{detector, recognizerModel, eyeState} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("model missing, run scripts/download-models: %v", err)
		}
	}
	photo, err := fetchSamplePhoto(t)
	if err != nil {
		t.Skipf("sample photo unavailable (offline?): %v", err)
	}
	img, err := engine.DecodeImage(photo)
	if err != nil {
		t.Fatalf("decoding sample photo: %v", err)
	}
	faceEngine, err := engine.New(engine.Options{
		DetectorPath:   detector,
		RecognizerPath: recognizerModel,
		EyeStatePath:   eyeState,
	})
	if err != nil {
		t.Fatalf("building engine: %v", err)
	}
	defer faceEngine.Close()
	provider, ok := faceEngine.(engine.EyeStateProvider)
	if !ok || !provider.EyesOpenSupported() {
		t.Fatalf("engine must report eye-state support when the model is loaded")
	}
	faces, err := faceEngine.Extract(img)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(faces) == 0 {
		t.Fatalf("no face detected in the sample photo")
	}
	if faces[0].EyesOpen == nil {
		t.Fatalf("accepted face must carry an eye state")
	}
	if !*faces[0].EyesOpen {
		t.Fatalf("the sample photo has open eyes (p=%.3f)", faces[0].EyeOpenProbability)
	}
}

// TestIntegrationEngineRecognizesRealFace runs the full ONNX Runtime
// pipeline against a real photo. It requires:
//   - the models under $FACE_RECOGNITION_MODELS (scripts/download-models)
//   - the onnxruntime shared library loadable (FACE_RECOGNITION_ORT_LIB)
//   - network access to fetch the classic OpenCV sample photo on first run
//
// The test is skipped when the models are absent so plain CI still passes.
func TestIntegrationEngineRecognizesRealFace(t *testing.T) {
	modelsDir := os.Getenv("FACE_RECOGNITION_MODELS")
	if modelsDir == "" {
		modelsDir = "models"
	}
	detector := filepath.Join(modelsDir, "face_detection_yunet.onnx")
	recognizerModel := filepath.Join(modelsDir, "face_recognition_sface.onnx")
	if _, err := os.Stat(detector); err != nil {
		t.Skipf("detector model missing, run scripts/download-models: %v", err)
	}
	if _, err := os.Stat(recognizerModel); err != nil {
		t.Skipf("recognizer model missing, run scripts/download-models: %v", err)
	}

	photo, err := fetchSamplePhoto(t)
	if err != nil {
		t.Skipf("sample photo unavailable (offline?): %v", err)
	}
	img, err := engine.DecodeImage(photo)
	if err != nil {
		t.Fatalf("decoding sample photo: %v", err)
	}

	faceEngine, err := engine.New(engine.Options{
		DetectorPath:   detector,
		RecognizerPath: recognizerModel,
	})
	if err != nil {
		t.Fatalf("building engine: %v", err)
	}
	defer faceEngine.Close()

	faces, err := faceEngine.Extract(img)
	if err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	if len(faces) == 0 {
		t.Fatalf("no face detected in the sample photo")
	}
	largest := faces[0]
	if largest.Face.Score < 0.5 {
		t.Fatalf("detector confidence too low: %v", largest.Face.Score)
	}
	if len(largest.Embedding) != 128 {
		t.Fatalf("SFace embedding dimension = %d, want 128", len(largest.Embedding))
	}
	if largest.Quality.FaceSize <= 0 {
		t.Fatalf("quality assessment missing: %+v", largest.Quality)
	}

	// re-extracting must be deterministic enough for self-recognition
	again, err := faceEngine.Extract(img)
	if err != nil {
		t.Fatalf("second extract failed: %v", err)
	}
	if len(again) == 0 {
		t.Fatalf("second pass found no face")
	}
	similarity := recognizer.Match(again[0].Embedding, []recognizer.Template{
		{EmployeeID: 1, EmployeeNo: "T", Name: "self", Embedding: largest.Embedding},
	}, recognizer.DefaultThresholds)
	if similarity.Status != "known" {
		t.Fatalf("identical photo must self-match, got %+v", similarity)
	}
}

// TestIntegrationPersonDetection verifies the optional whole-body detector on
// the classic sample photo (a person from the waist up).
func TestIntegrationPersonDetection(t *testing.T) {
	modelsDir := os.Getenv("FACE_RECOGNITION_MODELS")
	if modelsDir == "" {
		modelsDir = "models"
	}
	detector := filepath.Join(modelsDir, "face_detection_yunet.onnx")
	recognizerModel := filepath.Join(modelsDir, "face_recognition_sface.onnx")
	personModel := filepath.Join(modelsDir, "object_detection_yolox_2022nov.onnx")
	for _, path := range []string{detector, recognizerModel, personModel} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("model missing, run scripts/download-models: %v", err)
		}
	}
	photo, err := fetchSamplePhoto(t)
	if err != nil {
		t.Skipf("sample photo unavailable (offline?): %v", err)
	}
	img, err := engine.DecodeImage(photo)
	if err != nil {
		t.Fatalf("decoding sample photo: %v", err)
	}
	faceEngine, err := engine.New(engine.Options{
		DetectorPath:       detector,
		RecognizerPath:     recognizerModel,
		PersonDetectorPath: personModel,
	})
	if err != nil {
		t.Fatalf("building engine: %v", err)
	}
	defer faceEngine.Close()
	provider, ok := faceEngine.(engine.PersonDetectorProvider)
	if !ok || !provider.PersonDetectionSupported() {
		t.Fatalf("engine must report person detection when the model is loaded")
	}
	persons, err := provider.DetectPersons(img)
	if err != nil {
		t.Fatalf("detect persons: %v", err)
	}
	if len(persons) == 0 {
		t.Fatalf("the sample photo must contain one person")
	}
	if persons[0].BBoxXYXY[2]-persons[0].BBoxXYXY[0] < 100 {
		t.Fatalf("person box too small: %+v", persons[0])
	}
}

// TestIntegrationPersonReid verifies the optional re-identification model: it
// embeds the detected person, is deterministic for the same crop, and puts a
// background crop far from the person embedding.
func TestIntegrationPersonReid(t *testing.T) {
	modelsDir := os.Getenv("FACE_RECOGNITION_MODELS")
	if modelsDir == "" {
		modelsDir = "models"
	}
	detector := filepath.Join(modelsDir, "face_detection_yunet.onnx")
	recognizerModel := filepath.Join(modelsDir, "face_recognition_sface.onnx")
	personModel := filepath.Join(modelsDir, "object_detection_yolox_2022nov.onnx")
	reidModel := filepath.Join(modelsDir, "person_reid_vit_tiny.onnx")
	for _, path := range []string{detector, recognizerModel, personModel, reidModel} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("model missing, run scripts/download-models: %v", err)
		}
	}
	photo, err := fetchSamplePhoto(t)
	if err != nil {
		t.Skipf("sample photo unavailable (offline?): %v", err)
	}
	img, err := engine.DecodeImage(photo)
	if err != nil {
		t.Fatalf("decoding sample photo: %v", err)
	}
	faceEngine, err := engine.New(engine.Options{
		DetectorPath:       detector,
		RecognizerPath:     recognizerModel,
		PersonDetectorPath: personModel,
		PersonReidPath:     reidModel,
	})
	if err != nil {
		t.Fatalf("building engine: %v", err)
	}
	defer faceEngine.Close()

	reidProvider, ok := faceEngine.(engine.PersonReidProvider)
	if !ok || !reidProvider.PersonReidSupported() {
		t.Fatalf("engine must report reid support when the model is loaded")
	}
	personProvider := faceEngine.(engine.PersonDetectorProvider)
	persons, err := personProvider.DetectPersons(img)
	if err != nil {
		t.Fatalf("detect persons: %v", err)
	}
	if len(persons) == 0 {
		t.Fatalf("the sample photo must contain one person")
	}

	person := persons[0]
	embedding, err := reidProvider.EmbedPerson(img, person)
	if err != nil {
		t.Fatalf("embed person: %v", err)
	}
	if len(embedding) != 512 {
		t.Fatalf("expected 512-dim embedding, got %d", len(embedding))
	}
	if norm := cosineNorm(embedding); norm < 0.999 || norm > 1.001 {
		t.Fatalf("embedding must be L2-normalized, norm=%f", norm)
	}

	again, err := reidProvider.EmbedPerson(img, person)
	if err != nil {
		t.Fatalf("embed person again: %v", err)
	}
	if self := cosineSimilarity(embedding, again); self < 0.9999 {
		t.Fatalf("same crop must embed identically, cosine=%f", self)
	}

	// a corner crop that is clearly background must be far from the person
	bg := engine.PersonBox{BBoxXYXY: [4]float32{0, 0, 120, 240}}
	bgEmbedding, err := reidProvider.EmbedPerson(img, bg)
	if err != nil {
		t.Fatalf("embed background: %v", err)
	}
	if bgEmbedding == nil {
		t.Fatalf("background crop must still produce an embedding")
	}
	if dist := cosineSimilarity(embedding, bgEmbedding); dist > 0.85 {
		t.Fatalf("person and background embeddings too close: cosine=%f", dist)
	}

	// Alternate distinct crops so a racing overwrite of row zero is observable.
	t.Run("concurrent crops", func(t *testing.T) {
		for i := range 4 {
			t.Run("embed", func(t *testing.T) {
				t.Parallel()
				box, want := person, embedding
				if i%2 == 1 {
					box, want = bg, bgEmbedding
				}
				got, err := reidProvider.EmbedPerson(img, box)
				if err != nil || !(cosineSimilarity(got, want) >= 0.9999) {
					t.Fatalf("concurrent embedding: cosine=%f err=%v", cosineSimilarity(got, want), err)
				}
			})
		}
	})
	t.Run("close during inference", func(t *testing.T) {
		// The engine's deferred Close also exercises repeated ReID cleanup.
		r := faceEngine.(*ortEngine).reid
		done := make(chan error, 1)
		go func() { done <- r.close() }()
		got, err := reidProvider.EmbedPerson(img, person)
		if closeErr := <-done; closeErr != nil {
			t.Fatal(closeErr)
		}
		if !errors.Is(err, engine.ErrEngineUnavailable) && (err != nil || !(cosineSimilarity(got, embedding) >= 0.9999)) {
			t.Fatalf("unexpected result during close: cosine=%f err=%v", cosineSimilarity(got, embedding), err)
		}
		if reidProvider.PersonReidSupported() {
			t.Fatal("closed provider still reports ReID support")
		}
		if _, err := reidProvider.EmbedPerson(img, person); !errors.Is(err, engine.ErrEngineUnavailable) {
			t.Fatalf("embedding after close: %v", err)
		}
	})
}

// cosineSimilarity is the dot product of two L2-normalized vectors.
func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	dot := 0.0
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

// cosineNorm is the L2 norm of a vector.
func cosineNorm(a []float32) float64 {
	sum := 0.0
	for _, v := range a {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum)
}
