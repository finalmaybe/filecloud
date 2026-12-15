package library

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

const maxReuseBlocks = 32

type uploadProof struct {
	BlockID string `json:"BlockId"`
	Size    int64
	Proof   string
}

// A distinct AEAD domain keeps a challenge from doubling as a receipt.
func proofScope(owner, lib string) []byte {
	return []byte("upload-proof/" + owner + "/" + lib)
}

func (h *handler) reuseUploadBlocks(w http.ResponseWriter, r *http.Request) {
	owner, lib, ok := h.objectLibrary(w, r)
	if !ok {
		return
	}
	var q struct {
		Challenge string
		Blocks    []uploadProof
	}
	if !h.uploadJSON(w, r, 16<<10, &q) {
		return
	}
	if len(q.Blocks) > maxReuseBlocks {
		h.writeError(w, http.StatusRequestEntityTooLarge, 3005, "too many blocks")
		return
	}
	if _, valid := h.openUpload(proofScope(owner, lib), q.Challenge, 0); !valid || len(q.Blocks) == 0 {
		h.invalid(w)
		return
	}
	for _, b := range q.Blocks {
		if !object.ValidID(b.BlockID) || !object.ValidID(b.Proof) || b.Size < 1 || b.Size > object.MaxBlockSize {
			h.invalid(w)
			return
		}
	}
	release, err := h.store.AcquireObjectUpload(owner)
	if err != nil {
		h.handleUploadError(w, err)
		return
	}
	defer release()
	done := h.store.UseTransfer(owner, lib)
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), h.uploadTimeout)
	defer cancel()
	receipts := make([]string, len(q.Blocks))
	buf := make([]byte, 64<<10)
	for i, b := range q.Blocks {
		receipts[i], err = h.proveUploadBlock(ctx, owner, lib, q.Challenge, b, buf)
		if err != nil {
			h.writeBrowseError(w, err)
			return
		}
	}
	h.writeJSON(w, http.StatusOK, struct {
		RetCode  int
		Message  string
		Receipts []string
	}{0, "success", receipts})
}

func (h *handler) proveUploadBlock(ctx context.Context, owner, lib, challenge string, b uploadProof, buf []byte) (string, error) {
	f, size, err := h.store.GetObject(ctx, owner, lib, "blocks", b.BlockID)
	if errors.Is(err, storage.ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if size != b.Size {
		return "", nil
	}
	// Prefix the actual bytes, not their public SHA-256. A miss and a wrong
	// proof both require a normal upload and neither renews the GC grace period.
	digest, proof := sha256.New(), sha256.New()
	io.WriteString(proof, challenge)
	n, err := io.CopyBuffer(io.MultiWriter(digest, proof), contextReader{ctx: ctx, reader: f}, buf)
	if err != nil {
		return "", err
	}
	want, _ := hex.DecodeString(b.Proof)
	id := digest.Sum(nil)
	if n != size || hex.EncodeToString(id) != b.BlockID || subtle.ConstantTimeCompare(proof.Sum(nil), want) != 1 {
		return "", nil
	}
	if present, err := h.store.CheckForUpload(ctx, owner, lib, "blocks", b.BlockID); err != nil || !present {
		return "", err
	}
	return h.sealUpload(uploadScope(owner, lib, size), id), nil
}
