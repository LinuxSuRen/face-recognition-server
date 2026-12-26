package models

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
)

// Download statuses reported to the UI.
const (
	StatusIdle        = "idle"        // nothing scheduled, some files still missing
	StatusDownloading = "downloading" // a background worker is fetching files
	StatusReady       = "ready"       // every artifact verified on disk
	StatusError       = "error"       // the worker stopped after one or more failures
	StatusDisabled    = "disabled"    // auto download is off
)

// File state per artifact.
const (
	FilePending     = "pending"
	FileDownloading = "downloading"
	FileReady       = "ready"
	FileError       = "error"
)

// FileState is the UI projection of one model file.
type FileState struct {
	File    string `json:"file"`
	Path    string `json:"path"`
	URL     string `json:"url"`
	Size    int64  `json:"size"`
	Written int64  `json:"written"`
	Percent int    `json:"percent"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
	Attempt int    `json:"attempt"`
}

// Snapshot is a consistent, serializable view of the downloader.
type Snapshot struct {
	Status       string      `json:"status"`
	Dir          string      `json:"dir"`
	Total        int         `json:"total"`
	Done         int         `json:"done"`
	BytesWritten int64       `json:"bytes_written"`
	BytesTotal   int64       `json:"bytes_total"`
	Error        string      `json:"error,omitempty"`
	Files        []FileState `json:"files"`
}

// Downloader fetches the missing model artifacts in the background and keeps
// a thread-safe progress report that the API surfaces while the download runs.
type Downloader struct {
	mu        sync.Mutex
	dir       string
	logger    *slog.Logger
	artifacts []Artifact

	files        []FileState
	index        map[string]int
	status       string
	err          string
	bytesWritten int64
	bytesTotal   int64

	startOnce sync.Once
	done      chan struct{}
	doneOnce  sync.Once
}

// NewDownloader builds a background downloader for the standard artifacts.
func NewDownloader(dir string, logger *slog.Logger) *Downloader {
	return newDownloader(dir, Default(), logger)
}

func newDownloader(dir string, artifacts []Artifact, logger *slog.Logger) *Downloader {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	downloader := &Downloader{
		dir:       dir,
		logger:    logger,
		artifacts: artifacts,
		files:     make([]FileState, 0, len(artifacts)),
		index:     make(map[string]int, len(artifacts)),
		status:    StatusIdle,
		done:      make(chan struct{}),
	}
	readyCount := 0
	for _, artifact := range artifacts {
		path := filepath.Join(dir, artifact.File)
		state := FileState{
			File:    artifact.File,
			Path:    path,
			URL:     artifact.URL,
			Size:    artifact.Size,
			Status:  FilePending,
			Attempt: 0,
		}
		downloader.bytesTotal += artifact.Size
		if ready(path, artifact) {
			state.Status = FileReady
			state.Written = artifact.Size
			state.Percent = 100
			downloader.bytesWritten += artifact.Size
			readyCount++
		}
		downloader.index[artifact.File] = len(downloader.files)
		downloader.files = append(downloader.files, state)
	}
	if readyCount == len(artifacts) {
		downloader.status = StatusReady
		downloader.finish()
	}
	return downloader
}

// Disable marks the downloader as administratively off; Start then does
// nothing and the UI reports StatusDisabled.
func (d *Downloader) Disable() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.status != StatusReady {
		d.status = StatusDisabled
		d.finish()
	}
}

// Start launches the background worker exactly once. It is a no-op when all
// files are already present or auto download is disabled.
func (d *Downloader) Start(ctx context.Context) {
	d.startOnce.Do(func() {
		d.mu.Lock()
		if d.status == StatusReady || d.status == StatusDisabled {
			d.mu.Unlock()
			return
		}
		d.status = StatusDownloading
		d.mu.Unlock()
		go d.run(ctx)
	})
}

// Done is closed once the downloader reaches a terminal state (ready, error
// or disabled), letting callers react to completion.
func (d *Downloader) Done() <-chan struct{} { return d.done }

// Snapshot returns the current progress report.
func (d *Downloader) Snapshot() Snapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snapshotLocked()
}

func (d *Downloader) snapshotLocked() Snapshot {
	done := 0
	for _, file := range d.files {
		if file.Status == FileReady {
			done++
		}
	}
	files := make([]FileState, len(d.files))
	copy(files, d.files)
	return Snapshot{
		Status:       d.status,
		Dir:          d.dir,
		Total:        len(files),
		Done:         done,
		BytesWritten: d.bytesWritten,
		BytesTotal:   d.bytesTotal,
		Error:        d.err,
		Files:        files,
	}
}

// run downloads every missing artifact in order, continuing past a failed
// file so one broken URL does not block the rest. Any failure flips the final
// status to error; the per-file error is kept for the UI.
func (d *Downloader) run(ctx context.Context) {
	for _, artifact := range d.artifacts {
		if ctx.Err() != nil {
			d.setTerminal(StatusError, ctx.Err().Error())
			return
		}
		path := filepath.Join(d.dir, artifact.File)
		if ready(path, artifact) {
			d.mark(artifact.File, FileReady, "", artifact.Size)
			continue
		}
		d.mark(artifact.File, FileDownloading, "", 0)
		err := download(ctx, artifact, path, d.logger, d.onProgress)
		if err == nil {
			d.mark(artifact.File, FileReady, "", artifact.Size)
			continue
		}
		d.mark(artifact.File, FileError, err.Error(), 0)
		d.mu.Lock()
		d.err = "模型 " + artifact.File + " 下载失败：" + err.Error()
		d.mu.Unlock()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			d.setTerminal(StatusError, d.errMessage())
			return
		}
	}
	d.mu.Lock()
	failed := d.err != ""
	status := StatusReady
	if failed {
		status = StatusError
	}
	d.mu.Unlock()
	d.setTerminal(status, d.errMessage())
}

// onProgress updates the per-file counters as chunks arrive.
func (d *Downloader) onProgress(file string, written int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	index, ok := d.index[file]
	if !ok {
		return
	}
	state := &d.files[index]
	previous := state.Written
	state.Written = written
	state.Status = FileDownloading
	if state.Size > 0 {
		state.Percent = int(written * 100 / state.Size)
		if state.Percent > 100 {
			state.Percent = 100
		}
	}
	d.bytesWritten += written - previous
}

// mark sets a file's terminal state and adjusts the aggregate counters.
func (d *Downloader) mark(file, status, message string, finalWritten int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	index, ok := d.index[file]
	if !ok {
		return
	}
	state := &d.files[index]
	previous := state.Written
	switch status {
	case FileReady:
		state.Written = state.Size
		state.Percent = 100
	case FileDownloading:
		if finalWritten > state.Written {
			state.Written = finalWritten
		}
	}
	state.Status = status
	state.Error = message
	d.bytesWritten += state.Written - previous
}

// errMessage reads the aggregate error under lock.
func (d *Downloader) errMessage() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

func (d *Downloader) setTerminal(status, message string) {
	d.mu.Lock()
	d.status = status
	if message != "" {
		d.err = message
	}
	d.mu.Unlock()
	d.finish()
}

// finish closes the done channel once.
func (d *Downloader) finish() {
	d.doneOnce.Do(func() {
		close(d.done)
	})
}
