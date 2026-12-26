package library

import (
	"bytes"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"

	"github.com/mingming-cn/filecloud/internal/storage"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// Keep decoding separate from the much smaller directory traversal budget.
var thumbnailSlots = make(chan struct{}, 2)

func (c *Catalog) thumbnail(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	select {
	case thumbnailSlots <- struct{}{}:
		defer func() { <-thumbnailSlots }()
	case <-ctx.Done():
		return
	}
	done := h.store.UseLibrary(owner, lib)
	defer done()
	q := r.URL.Query()
	file, err := c.OpenSnapshotFile(ctx, owner, VersionTarget{LibraryID: lib, CommitID: q.Get("CommitId"), Path: q.Get("Path")})
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	if file.Size > 32<<20 {
		h.writeError(w, 413, 1000, "image too large")
		return
	}
	content := file.Content(ctx)
	cfg, _, err := image.DecodeConfig(content)
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 24_000_000/cfg.Height {
		h.writeError(w, 415, 1000, "unsupported image dimensions")
		return
	}
	_, _ = content.Seek(0, 0)
	img, _, err := image.Decode(content)
	if err != nil {
		h.writeError(w, 415, 1000, "invalid image")
		return
	}
	long := max(384, cfg.Width, cfg.Height)
	out := image.NewRGBA(image.Rect(0, 0, max(1, 384*cfg.Width/long), max(1, 384*cfg.Height/long)))
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src)
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 82}); err != nil {
		h.internal(w, "encode thumbnail", err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(buf.Bytes())
}

func (c *Catalog) space(w http.ResponseWriter, r *http.Request) {
	h := c.core
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	ctx, release, err := c.admit(r.Context(), owner)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	defer release()
	done := h.store.UseLibrary(owner, lib)
	defer done()
	l, err := h.store.GetLibrary(ctx, owner, lib)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	usage, err := h.store.LibrarySpace(ctx, l, h.now())
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	current, err := h.store.GetLibrary(ctx, owner, lib)
	if err != nil {
		h.writeBrowseError(w, err)
		return
	}
	if current.HeadVersion != l.HeadVersion || current.Retention != l.Retention {
		c.changeError(w, storage.ErrHeadConflict)
		return
	}
	h.writeJSON(w, 200, struct {
		RetCode  int
		CommitId *string
		storage.SpaceUsage
	}{0, l.HeadCommitID, usage})
}
