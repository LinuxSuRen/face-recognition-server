// Package models fetches the YuNet / SFace ONNX files the engine needs.
//
// A fresh checkout has no models directory (it is gitignored), so the server
// downloads the two OpenCV Zoo artifacts on first boot instead of degrading to
// the "models_missing" engine reason. Downloads are pinned by size and SHA-256,
// written to a .part file and renamed only after verification, so an interrupted
// or tampered download can never be loaded as a model.
package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// File names the engine loads from the models directory.
const (
	DetectorFile   = "face_detection_yunet.onnx"
	RecognizerFile = "face_recognition_sface.onnx"
	// EyeStateFile classifies one eye crop as open or closed; the guard uses
	// it to treat a resting (eyes closed) face as "not present".
	EyeStateFile = "open_closed_eye.onnx"
	// PersonDetectorFile detects whole bodies so the guard keeps the identity
	// attached to a person whose face is out of view (head down, turned away).
	PersonDetectorFile = "object_detection_yolox_2022nov.onnx"
	// PersonReidFile turns a whole-body crop into a re-identification
	// embedding so the guard can tell "the same person is still here" from
	// "somebody else took the seat" while the face is out of view.
	PersonReidFile = "person_reid_vit_tiny.onnx"
)

// opencvZooBase points at the Apache-2.0 licensed opencv_zoo artifacts.
const opencvZooBase = "https://github.com/opencv/opencv_zoo/raw/main/models"

// eyeStateURL points at the Apache-2.0 licensed OpenVINO Open Model Zoo
// artifact (open-closed-eye-0001).
const eyeStateURL = "https://storage.openvinotoolkit.org/repositories/open_model_zoo/public/2022.1/open-closed-eye-0001/open_closed_eye.onnx"

// personDetectorURL points at the Apache-2.0 licensed opencv_zoo YOLOX export
// (COCO 80 classes; class 0 is "person").
const personDetectorURL = "https://github.com/opencv/opencv_zoo/raw/main/models/object_detection_yolox/object_detection_yolox_2022nov.onnx"

// personReidURL points at the Apache-2.0 licensed ViT-Tiny person re-identification
// ONNX (commercial-safe training data). Input [8,3,256,128] RGB ImageNet-normalized,
// output [8,512] L2-normalized embeddings.
const personReidURL = "https://huggingface.co/obendidi/reid-vit-tiny-ONNX/resolve/a8b6bfced2ddd201134ef5b5ce43e74eac997dec/onnx/model.onnx"

// downloadAttempts bounds retries per artifact; GitHub raw occasionally drops
// long transfers on flaky links.
const downloadAttempts = 4

// errIntegrity marks a download that arrived complete but wrong. Retrying the
// same bytes cannot fix a digest mismatch, so it aborts immediately.
var errIntegrity = errors.New("integrity check failed")

// ProgressFunc reports the bytes written so far for one file mid-download.
type ProgressFunc func(file string, written int64)

// Artifact is one downloadable model file.
type Artifact struct {
	// File is the local name inside the models directory.
	File string
	// URL is the upstream source.
	URL string
	// SHA256 is the expected lowercase hex digest of the whole file.
	SHA256 string
	// Size is the expected byte length.
	Size int64
}

// Default lists the artifacts the inference engine loads.
func Default() []Artifact {
	return []Artifact{
		{
			File:   DetectorFile,
			URL:    opencvZooBase + "/face_detection_yunet/face_detection_yunet_2023mar.onnx",
			SHA256: detectorSHA256,
			Size:   detectorSize,
		},
		{
			File:   RecognizerFile,
			URL:    opencvZooBase + "/face_recognition_sface/face_recognition_sface_2021dec.onnx",
			SHA256: recognizerSHA256,
			Size:   recognizerSize,
		},
		{
			File:   EyeStateFile,
			URL:    eyeStateURL,
			SHA256: eyeStateSHA256,
			Size:   eyeStateSize,
		},
		{
			File:   PersonDetectorFile,
			URL:    personDetectorURL,
			SHA256: personDetectorSHA256,
			Size:   personDetectorSize,
		},
		{
			File:   PersonReidFile,
			URL:    personReidURL,
			SHA256: personReidSHA256,
			Size:   personReidSize,
		},
	}
}

// Missing reports the artifacts absent or truncated in dir, so callers can log
// what is about to be fetched before touching the network.
func Missing(dir string) []Artifact {
	var missing []Artifact
	for _, artifact := range Default() {
		if !ready(filepath.Join(dir, artifact.File), artifact) {
			missing = append(missing, artifact)
		}
	}
	return missing
}

// Ensure downloads every missing artifact into dir and returns once they are
// verified. Existing files of the pinned size are left untouched so a manual
// download (scripts/download-models.sh) is never re-fetched.
func Ensure(ctx context.Context, dir string, logger *slog.Logger) error {
	return ensure(ctx, dir, Default(), logger)
}

func ensure(ctx context.Context, dir string, artifacts []Artifact, logger *slog.Logger) error {
	return ensureProgressed(ctx, dir, artifacts, logger, nil)
}

// ensureProgressed is ensure with a progress hook that fires on every written
// chunk; the Downloader uses it to surface live progress to the UI.
func ensureProgressed(ctx context.Context, dir string, artifacts []Artifact, logger *slog.Logger, progress ProgressFunc) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating models directory %s: %w", dir, err)
	}
	for _, artifact := range artifacts {
		target := filepath.Join(dir, artifact.File)
		if ready(target, artifact) {
			continue
		}
		if err := download(ctx, artifact, target, logger, progress); err != nil {
			return err
		}
	}
	return nil
}

// ready reports whether path already looks like the expected artifact. Size is
// used as the cheap check; the digest is re-verified after every download.
func ready(path string, artifact Artifact) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() == artifact.Size
}

func download(ctx context.Context, artifact Artifact, target string, logger *slog.Logger, progress ProgressFunc) error {
	logger.Info("[models] downloading model",
		"file", artifact.File, "bytes", artifact.Size, "url", artifact.URL)
	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		if attempt > 1 {
			delay := time.Duration(attempt-1) * 2 * time.Second
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			logger.Warn("[models] retrying download",
				"file", artifact.File, "attempt", attempt, "delay", delay.String())
		}
		err := fetchOnce(ctx, artifact, target, logger, progress)
		if err == nil {
			logger.Info("[models] model ready", "file", artifact.File, "bytes", artifact.Size)
			return nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, errIntegrity) {
			return err
		}
		lastErr = err
		logger.Warn("[models] download attempt failed", "file", artifact.File, "attempt", attempt, "error", err)
	}
	return fmt.Errorf("downloading %s: %w", artifact.File, lastErr)
}

// fetchOnce performs one download into target via a .part file.
func fetchOnce(ctx context.Context, artifact Artifact, target string, logger *slog.Logger, progress ProgressFunc) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, artifact.URL, nil)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected HTTP status %d", response.StatusCode)
	}

	partial := target + ".part"
	file, err := os.Create(partial)
	if err != nil {
		return fmt.Errorf("creating %s: %w", partial, err)
	}
	hasher := sha256.New()
	progressWriter := &progressWriter{
		total:      artifact.Size,
		logger:     logger,
		file:       artifact.File,
		onProgress: progress,
	}
	written, copyErr := io.Copy(io.MultiWriter(file, hasher, progressWriter), response.Body)
	closeErr := file.Close()
	if copyErr != nil {
		os.Remove(partial)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(partial)
		return closeErr
	}
	if artifact.Size > 0 && written != artifact.Size {
		os.Remove(partial)
		return fmt.Errorf("%w: size is %d bytes, want %d", errIntegrity, written, artifact.Size)
	}
	if sum := hex.EncodeToString(hasher.Sum(nil)); sum != artifact.SHA256 {
		os.Remove(partial)
		return fmt.Errorf("%w: sha256 is %s, want %s (upstream may have rotated the file)",
			errIntegrity, sum, artifact.SHA256)
	}
	if err := os.Rename(partial, target); err != nil {
		os.Remove(partial)
		return fmt.Errorf("finalizing %s: %w", target, err)
	}
	return nil
}

// httpClient allows long transfers (the recognizer is tens of MB) but gives up
// on a stalled connection instead of hanging boot forever.
var httpClient = &http.Client{Timeout: 30 * time.Minute}

// progressWriter logs each 25% step so a slow link visibly makes progress.
type progressWriter struct {
	total      int64
	written    int64
	next       int64
	logger     *slog.Logger
	file       string
	onProgress ProgressFunc
}

func (p *progressWriter) Write(chunk []byte) (int, error) {
	p.written += int64(len(chunk))
	if p.onProgress != nil {
		p.onProgress(p.file, p.written)
	}
	step := p.total / 4
	if step <= 0 || p.logger == nil {
		return len(chunk), nil
	}
	for p.next+step <= p.written && p.next+step < p.total {
		p.next += step
		p.logger.Info("[models] download progress", "file", p.file,
			"percent", p.next*100/p.total, "bytes", p.written)
	}
	return len(chunk), nil
}
