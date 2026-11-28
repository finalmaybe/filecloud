package webconsole

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strconv"
)

const (
	avatarPath            = "/user-settings/avatar"
	maxAvatarBytes        = 2 << 20
	maxAvatarRequestBytes = maxAvatarBytes + (16 << 10) // Allow multipart headers and boundaries.
	maxAvatarDimension    = 1024
)

var errAvatarTooLarge = errors.New("avatar upload too large")

func (c *console) avatar(w http.ResponseWriter, r *http.Request, who identity) {
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	data, err := c.Store.WebAvatar(r.Context(), who.user)
	switch {
	case err != nil:
		c.httpError(w, r, "服务暂不可用，请稍后重试。", http.StatusServiceUnavailable)
	case len(data) == 0:
		http.NotFound(w, r)
	default:
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}
}

func (c *console) uploadAvatar(w http.ResponseWriter, r *http.Request, who identity) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarRequestBytes)
	data, err := readAvatarUpload(r)
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge || errors.Is(err, errAvatarTooLarge) {
			c.showUserSettings(w, r, who, http.StatusRequestEntityTooLarge, "头像文件不能超过 2 MiB。")
		} else {
			c.showUserSettings(w, r, who, http.StatusBadRequest, "请选择一个头像文件。")
		}
		return
	}
	canonical, err := avatarPNG(data)
	if err != nil {
		c.showUserSettings(w, r, who, http.StatusBadRequest, "请选择能正常打开且宽、高均不超过 1024 像素的 PNG 或 JPEG 图片。")
		return
	}
	if err := c.Store.SetWebAvatar(r.Context(), who.user, canonical); err != nil {
		c.problem(w, r, who, err)
		return
	}
	http.Redirect(w, r, "/user-settings?saved=avatar", http.StatusSeeOther)
}

func readAvatarUpload(r *http.Request) ([]byte, error) {
	if r.ContentLength > maxAvatarRequestBytes {
		return nil, errAvatarTooLarge
	}
	form, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	part, err := form.NextRawPart()
	if err != nil {
		return nil, err
	}
	if part.FormName() != "avatar" || part.FileName() == "" {
		return nil, errors.New("missing avatar file")
	}
	data, err := io.ReadAll(io.LimitReader(part, maxAvatarBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAvatarBytes {
		return nil, errAvatarTooLarge
	}
	if _, err := form.NextRawPart(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("unexpected multipart part")
	}
	// Count any trailing request bytes against the cap even for chunked requests.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, err
	}
	return data, nil
}

func avatarPNG(data []byte) ([]byte, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if (format != "png" && format != "jpeg") || config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxAvatarDimension || config.Height > maxAvatarDimension {
		return nil, errors.New("unsupported avatar format or dimensions")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// Normalize to 8-bit pixels; never serve the original upload or its metadata.
	pixels := image.NewNRGBA(image.Rect(0, 0, config.Width, config.Height))
	draw.Draw(pixels, pixels.Bounds(), img, img.Bounds().Min, draw.Src)
	var out bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&out, pixels); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
