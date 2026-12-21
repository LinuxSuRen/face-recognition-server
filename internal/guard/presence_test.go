package guard

import (
	"context"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
)

// filledImage returns a dark image with a bright block at x.
func filledImage(width, height, blockX int) *engine.Image {
	img := engine.NewImage(width, height)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, 20, 20, 20)
		}
	}
	for y := height / 3; y < 2*height/3; y++ {
		for x := blockX; x < blockX+60 && x < width; x++ {
			img.Set(x, y, 230, 230, 230)
		}
	}
	return img
}

func TestMotionDetectorTracksMovement(t *testing.T) {
	detector := &motionDetector{}
	first := filledImage(320, 240, 40)
	static := filledImage(320, 240, 40)
	moved := filledImage(320, 240, 120)
	if score := detector.observe(first); score != 0 {
		t.Fatalf("the first frame cannot report motion, got %v", score)
	}
	if score := detector.observe(static); score >= motionThreshold {
		t.Fatalf("a static scene must stay below the motion threshold, got %v", score)
	}
	if score := detector.observe(moved); score <= motionThreshold {
		t.Fatalf("a moved block must exceed the motion threshold, got %v", score)
	}
}

// emptyTestEngine detects no faces; the presence flag must then come from
// motion only.
type emptyTestEngine struct{}

func (emptyTestEngine) Extract(_ *engine.Image) ([]engine.ExtractedFace, error) {
	return nil, nil
}
func (emptyTestEngine) ModelVersion() string { return "sface:test" }
func (emptyTestEngine) Close() error         { return nil }

func TestAnalyzerReportsPresenceFromMotionAndLingers(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	now := time.Now()
	clock := func() time.Time { return now }
	analyzer := &FaceAnalyzer{
		engine:     emptyTestEngine{},
		store:      st,
		thresholds: recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		now:        clock,
	}
	first := filledImage(320, 240, 40)
	verdict, err := analyzer.analyze(ctx, first)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Present {
		t.Fatalf("the very first frame has no motion baseline: %+v", verdict)
	}
	now = now.Add(700 * time.Millisecond)
	moved := filledImage(320, 240, 140)
	verdict, err = analyzer.analyze(ctx, moved)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if !verdict.Present || verdict.Motion <= motionThreshold {
		t.Fatalf("movement without a face must count as presence: %+v", verdict)
	}
	// static frames keep the presence linger alive
	now = now.Add(5 * time.Second)
	verdict, err = analyzer.analyze(ctx, moved)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if !verdict.Present {
		t.Fatalf("presence must linger for %v: %+v", presenceLinger, verdict)
	}
	// after the linger window a static empty scene is absent again
	now = now.Add(presenceLinger + time.Second)
	verdict, err = analyzer.analyze(ctx, moved)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Present {
		t.Fatalf("presence must expire after the linger window: %+v", verdict)
	}
}

func TestAnalyzerReportsPresentWhenAFaceIsDetected(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	analyzer := &FaceAnalyzer{
		engine:     &trustTestEngine{embedding: []float32{1, 0, 0}},
		store:      st,
		thresholds: recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		now:        time.Now,
	}
	verdict, err := analyzer.analyze(ctx, filledImage(320, 240, 40))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if !verdict.Present {
		t.Fatalf("a detected face must count as presence: %+v", verdict)
	}
}
