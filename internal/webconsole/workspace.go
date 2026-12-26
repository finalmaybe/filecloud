package webconsole

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/library"
	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func (c *console) workspaceRoutes(mux *http.ServeMux) {
	for route, title := range map[string]string{"search": "全局搜索", "photos": "相册", "storage": "存储空间"} {
		mux.HandleFunc("GET /"+route, c.private(func(w http.ResponseWriter, r *http.Request, who identity) {
			c.show(w, r, who, 200, c.locale(r).text(title), "discover", route, "")
		}))
	}
	mux.HandleFunc("GET /user-settings/devices", c.private(c.devices))
	mux.HandleFunc("POST /user-settings/devices", c.private(c.devices))
	mux.HandleFunc("GET /deleted-libraries", c.private(c.deletedLibraries))
	mux.HandleFunc("POST /deleted-libraries/{id}/restore", c.private(c.restoreLibrary))
	mux.HandleFunc("POST /libraries/{library}/manage", c.private(c.manageLibrary))
	mux.HandleFunc("GET /libraries/{library}/link", c.private(c.newLink))
	mux.HandleFunc("POST /libraries/{library}/link", c.private(c.newLink))
	mux.HandleFunc("GET /links", c.private(c.links))
	mux.HandleFunc("POST /links/{id}/revoke", c.private(c.links))
	mux.HandleFunc("POST /links/{id}/expiry", c.private(c.setLinkExpiry))
	mux.HandleFunc("GET /s/{key}", c.publicLink)
	mux.HandleFunc("POST /s/{key}", c.publicLink)
	mux.HandleFunc("GET /libraries/{library}/open", c.private(c.openMarked))
	mux.HandleFunc("GET /favorites", c.private(c.marks))
	mux.HandleFunc("GET /recent", c.private(c.marks))
	mux.HandleFunc("POST /favorites/remove", c.private(c.marks))
}
func (c *console) devices(w http.ResponseWriter, r *http.Request, who identity) {
	cookie, _ := r.Cookie(auth.BrowserCookieName)
	if r.Method == "POST" {
		value := r.PostForm.Get("session")
		var id int64
		if value != "others" {
			var err error
			id, err = strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				c.httpError(w, r, "无效表单", 400)
				return
			}
		}
		if err := c.Sessions.SignOutDevices(r.Context(), who.user, cookie.Value, id); err != nil {
			c.problem(w, r, who, err)
			return
		}
		http.Redirect(w, r, "/user-settings/devices", 303)
		return
	}
	devices, err := c.Sessions.Devices(r.Context(), who.user, cookie.Value)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	c.show(w, r, who, 200, c.locale(r).text("登录设备"), "devices", devices, "")
}
func (c *console) deletedLibraries(w http.ResponseWriter, r *http.Request, who identity) {
	items, err := c.Store.DeletedLibraries(r.Context(), who.user, time.Now())
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	c.show(w, r, who, 200, c.locale(r).text("最近删除"), "deleted-libraries", items, "")
}
func (c *console) restoreLibrary(w http.ResponseWriter, r *http.Request, who identity) {
	if err := c.Store.RestoreLibrary(r.Context(), who.user, r.PathValue("id"), time.Now()); err != nil {
		c.problem(w, r, who, err)
		return
	}
	http.Redirect(w, r, "/libraries", 303)
}
func (c *console) manageLibrary(w http.ResponseWriter, r *http.Request, who identity) {
	ctx := r.Context()
	id := r.PathValue("library")
	item, err := c.Store.GetLibrary(ctx, who.user, id)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	switch r.PostForm.Get("action") {
	case "rename":
		name, err := library.ValidateName(strings.TrimSpace(r.PostForm.Get("name")))
		if err != nil {
			c.httpError(w, r, "请输入有效的资料库名称（1–128 字）。", http.StatusBadRequest)
			return
		}
		err = c.Store.RenameLibrary(ctx, who.user, id, r.PostForm.Get("original"), name, time.Now())
		if errors.Is(err, storage.ErrLibraryExists) {
			c.httpError(w, r, "名称已被占用或资料库已变更，请核对后重试。", http.StatusConflict)
			return
		}
		if err != nil {
			c.problem(w, r, who, err)
			return
		}
		item.Name = name
	case "delete":
		version, err := strconv.ParseInt(r.PostForm.Get("version"), 10, 64)
		if err != nil || r.PostForm.Get("confirm") != item.Name {
			c.httpError(w, r, "请输入完整的资料库名称。", http.StatusBadRequest)
			return
		}
		err = c.Store.TrashLibrary(ctx, who.user, id, item.Name, version, time.Now())
		if errors.Is(err, storage.ErrHeadConflict) {
			c.httpError(w, r, "资料库已更新，请重新打开管理弹窗核对。", http.StatusConflict)
			return
		}
		if err != nil {
			c.problem(w, r, who, err)
			return
		}
	default:
		c.httpError(w, r, "无效表单", 400)
		return
	}
	if r.Header.Get("Accept") == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, item.Name)
		return
	}
	http.Redirect(w, r, "/libraries", 303)
}

type linkForm struct{ Library, Path, Kind, URL string }

func (c *console) newLink(w http.ResponseWriter, r *http.Request, who identity) {
	q := r.URL.Query()
	ctx := r.Context()
	l := storage.PublicLink{Owner: who.user, Library: r.PathValue("library"), Path: q.Get("path"), Snapshot: q.Get("commit"), Remaining: 1}
	if q.Get("collect") == "1" {
		l.Kind = "Collect"
		l.Snapshot = ""
		l.Remaining = 100
	}
	kind, headVersion, err := c.Catalog.LinkTarget(ctx, l)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	l.Kind = kind
	form := linkForm{Library: l.Library, Path: l.Path, Kind: kind}
	render := func(status int, msg string) {
		if r.Method == "POST" && r.Header.Get("Accept") == "text/plain" {
			if msg != "" {
				c.httpError(w, r, msg, status)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, form.URL)
			return
		}
		c.show(w, r, who, status, c.locale(r).text("创建链接"), "link-form", form, msg)
	}
	if r.Method == "GET" {
		render(200, "")
		return
	}
	days, err := strconv.Atoi(r.PostForm.Get("days"))
	if err != nil || days < 1 || days > 365 {
		render(400, "有效期为 1–365 天。")
		return
	}
	if password := r.PostForm.Get("password"); password != "" {
		l.PasswordHash, err = c.Sessions.LinkPassword(password, "", r.RemoteAddr, who.user)
		if err != nil {
			render(400, "请设置 6–128 字节的密码，或稍后重试。")
			return
		}
	}
	var id [32]byte
	rand.Read(id[:])
	l.ID = hex.EncodeToString(id[:])
	form.URL, err = c.linkURL(l.ID)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	l.Expires = time.Now().Add(time.Duration(days) * 24 * time.Hour).Unix()
	if err := c.Store.CreateLink(ctx, l, headVersion); err != nil {
		if errors.Is(err, storage.ErrHeadConflict) && r.Header.Get("Accept") == "text/plain" {
			c.httpError(w, r, "资料库已更新，请重新打开文件列表，再选择要操作的版本。", http.StatusConflict)
			return
		}
		c.problem(w, r, who, err)
		return
	}
	render(201, "")
}

func (c *console) links(w http.ResponseWriter, r *http.Request, who identity) {
	if r.Method == "POST" {
		if err := c.Store.RevokeLink(r.Context(), who.user, r.PathValue("id")); err != nil {
			c.problem(w, r, who, err)
			return
		}
		http.Redirect(w, r, "/links", 303)
		return
	}
	items, err := c.Store.UserLinks(r.Context(), who.user)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	links := make([]sharedItem, 0, len(items))
	for _, item := range items {
		address, err := c.linkURL(item.ID)
		if err != nil {
			c.problem(w, r, who, err)
			return
		}
		links = append(links, sharedItem{item, address})
	}
	c.show(w, r, who, 200, c.locale(r).text("我的分享"), "links", links, "")
}

func (c *console) publicLink(w http.ResponseWriter, r *http.Request) {
	unavailable := func() { c.httpError(w, r, "链接已失效或不可用。", 404) }
	ctx := r.Context()
	id, ok := c.publicLinkID(r.PathValue("key"))
	if !ok {
		unavailable()
		return
	}
	l, err := c.Store.LookupLink(ctx, id, time.Now())
	if err != nil {
		unavailable()
		return
	}
	done := c.Store.UseLibrary(l.Owner, l.Library)
	defer done()
	data := struct {
		Collect, Locked, Done bool
		Name                  string
	}{Collect: l.Kind == "Collect", Locked: l.PasswordHash != ""}
	if !data.Locked {
		data.Name = path.Base(l.Path)
	}
	render := func(status int, msg string) {
		c.render(w, r, status, page{View: "public-link", Title: "Filecloud", Data: data, Message: msg})
	}
	if r.Method != "POST" {
		if r.Method == http.MethodGet {
			_ = c.Store.RecordLinkAccess(ctx, id, false, time.Now())
		}
		render(200, "")
		return
	}
	verify := func(secret string) bool {
		if !data.Locked {
			return true
		}
		_, err := c.Sessions.LinkPassword(secret, l.PasswordHash, r.RemoteAddr, l.ID)
		if err != nil {
			render(403, "密码不正确或请求过于频繁。")
			return false
		}
		return true
	}
	if data.Collect {
		const maxSize = 32 << 20
		r.Body = http.MaxBytesReader(w, r.Body, maxSize+(64<<10))
		reader, err := r.MultipartReader()
		if err != nil {
			unavailable()
			return
		}
		part, err := reader.NextPart()
		if err != nil {
			unavailable()
			return
		}
		if data.Locked {
			if part.FormName() != "password" {
				unavailable()
				return
			}
			secret, err := io.ReadAll(io.LimitReader(part, 129))
			if err != nil {
				unavailable()
				return
			}
			if !verify(string(secret)) {
				return
			}
			part, err = reader.NextPart()
		}
		if err != nil || part.FormName() != "file" || part.FileName() == "" {
			render(400, "请选择一个文件。")
			return
		}
		if err := c.Catalog.CollectFile(ctx, l, part.FileName(), http.MaxBytesReader(w, part, maxSize)); err != nil {
			_, tooLarge := errors.AsType[*http.MaxBytesError](err)
			switch {
			case tooLarge:
				render(http.StatusRequestEntityTooLarge, "文件超过 32 MiB，请选择较小的文件。")
			case errors.Is(err, library.ErrHistoryBusy), errors.Is(err, storage.ErrUploadRateLimited):
				w.Header().Set("Retry-After", "1")
				render(http.StatusTooManyRequests, "服务繁忙，请稍后重试。")
			case errors.Is(err, storage.ErrLibraryNotFound):
				unavailable()
			default:
				render(http.StatusConflict, "提交失败，请检查文件大小或联系收件人。")
			}
			return
		}
		data.Done = true
		render(200, "")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		unavailable()
		return
	}
	if !verify(r.PostForm.Get("password")) {
		return
	}
	if kind, _, err := c.Catalog.LinkTarget(ctx, l); err != nil || kind != l.Kind {
		unavailable()
		return
	}
	response := &linkResponse{ResponseWriter: w}
	if err := c.Catalog.DownloadLink(response, r, l); err != nil {
		unavailable()
		return
	}
	if response.status == 0 || response.status == http.StatusOK || response.status == http.StatusPartialContent {
		_ = c.Store.RecordLinkAccess(ctx, id, true, time.Now())
	}
}

// ServeContent can respond with a precondition error without returning an error.
type linkResponse struct {
	http.ResponseWriter
	status int
}

func (r *linkResponse) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (c *console) openMarked(w http.ResponseWriter, r *http.Request, who identity) {
	id := r.PathValue("library")
	p := r.URL.Query().Get("path")
	if !object.ValidPath(p) || p == "." {
		c.problem(w, r, who, library.ErrInvalidPath)
		return
	}
	ctx := r.Context()
	tree, err := c.Catalog.DAVTree(ctx, who.user, id)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	e, err := tree.Entry(ctx, p)
	if err != nil || e.Type == "" {
		c.problem(w, r, who, storage.ErrLibraryNotFound)
		return
	}
	dest := "/libraries/" + id
	q := url.Values{"path": {p}}
	if e.Type == "File" {
		dest += "/file-preview"
		q.Set("commit", *tree.Library.HeadCommitID)
	}
	_ = c.Store.MarkFile(ctx, who.user, id, p, nil, time.Now())
	http.Redirect(w, r, dest+"?"+q.Encode(), 303)
}

type markView struct {
	storage.FileMark
	URL string
}

func (c *console) marks(w http.ResponseWriter, r *http.Request, who identity) {
	ctx := r.Context()
	if r.Method == "POST" {
		off := false
		if err := c.Store.MarkFile(ctx, who.user, r.PostForm.Get("lib"), r.PostForm.Get("path"), &off, time.Now()); err != nil {
			c.problem(w, r, who, err)
			return
		}
		http.Redirect(w, r, "/favorites", 303)
		return
	}
	items, err := c.Store.FileMarks(ctx, who.user, "")
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	favorites := r.URL.Path == "/favorites"
	title := "最近访问"
	if favorites {
		title = "收藏"
	}
	var entries []markView
	for _, m := range items {
		if favorites && !m.Favorite || !favorites && m.Visited == 0 {
			continue
		}
		target := "/libraries/" + m.Library + "/open?" + url.Values{"path": {m.Path}}.Encode()
		entries = append(entries, markView{m, target})
		if !favorites && len(entries) == 100 {
			break
		}
	}
	c.show(w, r, who, 200, c.locale(r).text(title), "marks", entries, "")
}
