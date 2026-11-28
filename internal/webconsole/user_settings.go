package webconsole

import (
	"errors"
	"net/http"

	"github.com/mingming-cn/filecloud/internal/storage"
)

type userSettingsPage struct {
	Language storage.WebLanguagePreference
	Failed   bool
}

func (c *console) userSettings(w http.ResponseWriter, r *http.Request, who identity) {
	status, message := http.StatusOK, ""
	if r.Method == http.MethodPost {
		pref := storage.WebLanguagePreference(r.PostForm.Get("language"))
		err := c.Store.SetWebLanguagePreference(r.Context(), who.user, pref)
		switch {
		case errors.Is(err, storage.ErrInvalidWebLanguagePreference):
			status, message = http.StatusBadRequest, "请选择有效的语言。"
		case err != nil:
			c.problem(w, r, who, err)
			return
		default:
			http.Redirect(w, r, "/user-settings?saved=1", http.StatusSeeOther)
			return
		}
	} else if r.URL.Query().Get("saved") == "1" {
		message = "语言设置已保存。"
	}
	data := userSettingsPage{Language: who.language, Failed: status != http.StatusOK}
	c.show(w, r, who, status, c.locale(r).text("用户设置"), "user-settings", data, message)
}
