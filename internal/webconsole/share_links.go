package webconsole

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/mingming-cn/filecloud/internal/storage"
)

var shareEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Sign the stable row ID, not the expiry. The database remains authoritative
// for revocation, password checks, expiry, snapshot and collection limits.
func (c *console) linkURL(id string) (string, error) {
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != sha256.Size {
		return "", errors.New("invalid public link ID")
	}
	token := append(raw, c.linkSignature(raw)...)
	return c.origin.String() + "/s/" + shareEncoding.EncodeToString(token), nil
}

func (c *console) linkSignature(id []byte) []byte {
	mac := hmac.New(sha256.New, c.linkKey)
	mac.Write(id)
	return mac.Sum(nil)
}

func (c *console) publicLinkID(key string) (string, bool) {
	// Earlier builds gave visitors two concatenated rand.Text() strings and
	// stored only their digest. Old URLs and signed URLs share a single row.
	if len(key) == 52 {
		id := sha256.Sum256([]byte(key))
		return hex.EncodeToString(id[:]), true
	}
	if len(key) != shareEncoding.EncodedLen(2*sha256.Size) {
		return "", false
	}
	raw, err := shareEncoding.DecodeString(key)
	if err != nil || len(raw) != 2*sha256.Size || shareEncoding.EncodeToString(raw) != key {
		return "", false
	}
	id := raw[:sha256.Size]
	return hex.EncodeToString(id), hmac.Equal(c.linkSignature(id), raw[sha256.Size:])
}

type sharedItem struct {
	storage.PublicLink
	URL string
}

func (c *console) setLinkExpiry(w http.ResponseWriter, r *http.Request, who identity) {
	seconds, err := strconv.ParseInt(r.PostForm.Get("expires"), 10, 64)
	now := time.Now().Unix()
	if err != nil || seconds <= now || seconds > now+365*86400 {
		c.httpError(w, r, "请选择未来 365 天内的到期时间。", http.StatusBadRequest)
		return
	}
	err = c.Store.SetLinkExpiry(r.Context(), who.user, r.PathValue("id"), seconds)
	if errors.Is(err, storage.ErrLibraryNotFound) {
		c.httpError(w, r, "链接已失效或不可用。", http.StatusNotFound)
		return
	}
	if err != nil {
		c.httpError(w, r, "服务暂不可用，请稍后重试。", http.StatusServiceUnavailable)
		return
	}
	if r.Header.Get("Accept") == "text/plain" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/links", http.StatusSeeOther)
}
