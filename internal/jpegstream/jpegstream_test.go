package jpegstream

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func TestScannerHandlesSplitFramesAndGarbage(t *testing.T) {
	frameA := []byte{0xFF, 0xD8, 1, 2, 3, 0xFF, 0xD9}
	frameB := []byte{0xFF, 0xD8, 9, 8, 7, 6, 0xFF, 0xD9}
	scanner := &Scanner{}

	frames := scanner.Feed([]byte{0x00, 0x01})
	if len(frames) != 0 {
		t.Fatalf("garbage alone must yield no frames, got %d", len(frames))
	}
	frames = scanner.Feed(frameA[:3])
	if len(frames) != 0 {
		t.Fatalf("partial frame must not be emitted, got %d", len(frames))
	}
	frames = scanner.Feed(frameA[3:])
	if len(frames) != 1 || !bytes.Equal(frames[0], frameA) {
		t.Fatalf("frame A not recovered: %v", frames)
	}
	frames = scanner.Feed(append(append([]byte{}, frameB...), frameA...))
	if len(frames) != 2 || !bytes.Equal(frames[0], frameB) || !bytes.Equal(frames[1], frameA) {
		t.Fatalf("back-to-back frames not recovered: %v", frames)
	}
}

func TestReadFramesStreamsAndCloses(t *testing.T) {
	frame := []byte{0xFF, 0xD8, 4, 2, 0xFF, 0xD9}
	reader := bytes.NewReader(append(append([]byte{0xAA}, frame...), frame...))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := ReadFrames(ctx, reader)
	var got [][]byte
	for chunk := range frames {
		got = append(got, chunk)
	}
	if len(got) != 2 {
		t.Fatalf("frames = %d, want 2", len(got))
	}
}

func TestTailBufferKeepsOnlyTheTail(t *testing.T) {
	buffer := NewTailBuffer(4)
	if _, err := buffer.Write([]byte("abcdef")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := buffer.String(); got != "cdef" {
		t.Fatalf("tail = %q, want %q", got, "cdef")
	}
}

func TestReadFramesStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader, writer := newBlockingReader()
	frames := ReadFrames(ctx, reader)
	writer <- []byte{0xFF, 0xD8, 1, 0xFF, 0xD9}
	select {
	case frame := <-frames:
		if len(frame) != 5 {
			t.Fatalf("unexpected frame %v", frame)
		}
	case <-time.After(time.Second):
		t.Fatalf("no frame delivered")
	}
	cancel()
	close(writer)
	select {
	case _, open := <-frames:
		if open {
			t.Fatalf("frames channel must close after cancel")
		}
	case <-time.After(time.Second):
		t.Fatalf("frames channel stayed open after cancel")
	}
}

// newBlockingReader returns a reader that yields only bytes pushed to the
// writer channel.
func newBlockingReader() (*chanReader, chan []byte) {
	chunks := make(chan []byte, 4)
	return &chanReader{chunks: chunks}, chunks
}

type chanReader struct {
	chunks chan []byte
	buffer []byte
}

func (r *chanReader) Read(p []byte) (int, error) {
	for len(r.buffer) == 0 {
		chunk, ok := <-r.chunks
		if !ok {
			return 0, io.EOF
		}
		r.buffer = chunk
	}
	n := copy(p, r.buffer)
	r.buffer = r.buffer[n:]
	return n, nil
}
