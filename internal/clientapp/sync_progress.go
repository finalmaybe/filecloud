package clientapp

import (
	"context"
	"encoding/json"
	"io"
	"time"
)

// Only the desktop's opt-in JSONL stream includes working paths. Counts are
// local to the current phase; network bytes exclude cached and copied blocks.
type progressKey struct{}
type syncProgress struct {
	Type                                 string `json:"type"`
	Stage, Path                          string
	Completed, Total                     int
	Bytes, TotalBytes, Transferred, Rate int64
	out                                  *json.Encoder
	start, last                          time.Time
}

func withSyncProgress(ctx context.Context, w io.Writer) context.Context {
	p := &syncProgress{Type: "progress", out: json.NewEncoder(w)}
	return context.WithValue(ctx, progressKey{}, p)
}
func progressFor(ctx context.Context) *syncProgress {
	p, _ := ctx.Value(progressKey{}).(*syncProgress)
	return p
}
func (p *syncProgress) begin(stage string, total int, size int64) {
	if p == nil {
		return
	}
	*p = syncProgress{Type: "progress", Stage: stage, Total: total, TotalBytes: size, out: p.out, start: time.Now()}
	p.emit(true)
}
func (p *syncProgress) files(stage string, paths []checkoutPath) {
	if p == nil {
		return
	}
	var n int
	var size int64
	for _, v := range paths {
		if v.kind == "File" {
			n++
			size += v.size
		}
	}
	p.begin(stage, n, size)
}
func (p *syncProgress) current(path string) {
	if p != nil {
		first := p.Path == ""
		p.Path = path
		p.emit(first)
	}
}
func (p *syncProgress) emit(force bool) {
	if p == nil || p.Stage == "" {
		return
	}
	now := time.Now()
	if !force && now.Sub(p.last) < 250*time.Millisecond {
		return
	}
	p.last = now
	p.Rate = int64(float64(p.Transferred) / max(now.Sub(p.start).Seconds(), 0.1))
	_ = p.out.Encode(p)
}
