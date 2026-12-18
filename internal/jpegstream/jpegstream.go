// Package jpegstream splits concatenated JPEG frames out of a raw byte
// stream and keeps a bounded tail of a subprocess' stderr for diagnostics.
//
// ffmpeg's mjpeg muxer writes a plain concatenation of JPEG images, which is
// how both the RTSP sessions and the local camera guard receive frames. JPEG
// entropy data can never contain 0xFFD9, so scanning for the SOI/EOI marker
// pair is a reliable frame delimiter.
package jpegstream

import (
	"context"
	"io"
	"sync"
)

var (
	jpegSOI = []byte{0xFF, 0xD8}
	jpegEOI = []byte{0xFF, 0xD9}
)

// Scanner reassembles concatenated JPEG frames from an arbitrary byte
// stream: bytes may arrive split across chunks, interleaved with garbage.
type Scanner struct {
	buffer []byte
}

// Feed appends raw bytes and returns every complete frame found so far.
func (s *Scanner) Feed(chunk []byte) [][]byte {
	s.buffer = append(s.buffer, chunk...)
	var frames [][]byte
	for {
		start := indexOf(s.buffer, jpegSOI)
		if start < 0 {
			s.trim(keepTail(s.buffer, len(jpegSOI)))
			return frames
		}
		end := indexOf(s.buffer[start+2:], jpegEOI)
		if end < 0 {
			// drop garbage before the marker, keep the partial frame
			s.trim(start)
			return frames
		}
		frameEnd := start + 2 + end + len(jpegEOI)
		frame := make([]byte, frameEnd-start)
		copy(frame, s.buffer[start:frameEnd])
		frames = append(frames, frame)
		s.trim(frameEnd)
	}
}

// trim drops bytes from the buffer head.
func (s *Scanner) trim(n int) {
	if n <= 0 {
		return
	}
	if n >= len(s.buffer) {
		s.buffer = s.buffer[:0]
		return
	}
	// copy in place to avoid unbounded growth
	copy(s.buffer, s.buffer[n:])
	s.buffer = s.buffer[:len(s.buffer)-n]
}

// keepTail returns how many trailing bytes to keep when no marker start was
// found: enough to recognize a marker split across chunks.
func keepTail(buffer []byte, markerLen int) int {
	if len(buffer) < markerLen {
		return len(buffer)
	}
	return markerLen - 1
}

func indexOf(haystack, needle []byte) int {
outer:
	for i := 0; i+len(needle) <= len(haystack); i++ {
		for j := range needle {
			if haystack[i+j] != needle[j] {
				continue outer
			}
		}
		return i
	}
	return -1
}

// ReadFrames drains r and emits every complete JPEG frame until the reader
// errors, closing the channel. The caller cancels the context to stop early.
func ReadFrames(ctx context.Context, r io.Reader) <-chan []byte {
	frames := make(chan []byte, 4)
	go func() {
		defer close(frames)
		scanner := &Scanner{}
		buffer := make([]byte, 64*1024)
		for {
			read, err := r.Read(buffer)
			if read > 0 {
				for _, frame := range scanner.Feed(buffer[:read]) {
					select {
					case frames <- frame:
					case <-ctx.Done():
						return
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return frames
}

// TailBuffer keeps the last keep bytes written to it, so a failed frame
// source can explain itself without unbounded memory.
type TailBuffer struct {
	mu   sync.Mutex
	data []byte
	keep int
}

// NewTailBuffer creates a buffer retaining at most keep bytes.
func NewTailBuffer(keep int) *TailBuffer {
	return &TailBuffer{keep: keep}
}

// Write implements io.Writer, always accepting every byte.
func (t *TailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.data = append(t.data, p...)
	if len(t.data) > t.keep {
		t.data = t.data[len(t.data)-t.keep:]
	}
	t.mu.Unlock()
	return len(p), nil
}

// String returns the retained tail.
func (t *TailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
