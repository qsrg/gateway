package console

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

// Routes 返回控制台 API 的路由（全部免鉴权，见 ADR-0003）。
func (a *API) Routes() []rest.Route {
	return []rest.Route{
		{Method: http.MethodGet, Path: "/_console/api/status", Handler: a.HandleStatus},
		{Method: http.MethodGet, Path: "/_console/api/servers", Handler: a.HandleServers},
		{Method: http.MethodPost, Path: "/_console/api/servers", Handler: a.HandleRegister},
		{Method: http.MethodGet, Path: "/_console/api/servers/:name/tools", Handler: a.serverTools},
		{Method: http.MethodDelete, Path: "/_console/api/servers/:name", Handler: a.deregister},
		{Method: http.MethodDelete, Path: "/_console/api/servers/:name/:instance", Handler: a.deregisterInstance},
		{Method: http.MethodGet, Path: "/_console/api/sessions", Handler: a.HandleSessions},
		{Method: http.MethodDelete, Path: "/_console/api/sessions/:id", Handler: a.kickSession},
		{Method: http.MethodGet, Path: "/_console/api/routes", Handler: a.HandleRoutes},
		{Method: http.MethodGet, Path: "/_console/api/api-services", Handler: a.HandleAPIServices},
		{Method: http.MethodGet, Path: "/_console/api/calls", Handler: a.HandleCalls},
		{Method: http.MethodGet, Path: "/_console/api/audits", Handler: a.HandleAudits},
		{Method: http.MethodGet, Path: "/_console/api/logs", Handler: a.HandleLogs},
	}
}

func (a *API) serverTools(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["name"]
	if !ok {
		writeErr(w, http.StatusBadRequest, "missing server name")
		return
	}
	a.HandleServerTools(w, r, name)
}

func (a *API) deregister(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["name"]
	if !ok {
		writeErr(w, http.StatusBadRequest, "missing server name")
		return
	}
	a.HandleDeregister(w, r, name)
}

func (a *API) deregisterInstance(w http.ResponseWriter, r *http.Request) {
	vars := pathvar.Vars(r)
	name, ok := vars["name"]
	instanceID, idOK := vars["instance"]
	if !ok || !idOK {
		writeErr(w, http.StatusBadRequest, "missing server or instance id")
		return
	}
	a.HandleDeregisterInstance(w, r, name, instanceID)
}

func (a *API) kickSession(w http.ResponseWriter, r *http.Request) {
	id, ok := pathvar.Vars(r)["id"]
	if !ok {
		writeErr(w, http.StatusBadRequest, "missing session id")
		return
	}
	a.HandleKickSession(w, r, id)
}

// dist 由前端构建生成（frontend: vite build --outDir ../internal/console/dist）。
//
//go:embed all:dist
var distFS embed.FS

// StaticHandler 提供 /_console 下的 SPA 静态资源，未命中文件回退 index.html（history 模式）。
func StaticHandler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/_console")
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			name = "index.html"
		}
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			name = "index.html"
			data, err = fs.ReadFile(sub, "index.html")
			if err != nil {
				http.Error(w, "console not built (run frontend build first)", http.StatusNotFound)
				return
			}
		}
		if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		_, _ = w.Write(data)
	})
}
