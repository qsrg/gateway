package mcpplane

import (
	"net/http"
	"time"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"

	"github.com/qsrg/gateway/internal/registry"
)

// New 按依赖组装 MCP 面。
func New(reg registry.Registry, mgr *UpstreamManager, version string,
	toolsListTimeout, toolsCallTimeout time.Duration, maxBody int64) *Plane {
	return &Plane{
		Reg:              reg,
		Mgr:              mgr,
		Store:            NewSessionStore(),
		Version:          version,
		MaxBody:          maxBody,
		ToolsListTimeout: toolsListTimeout,
		ToolsCallTimeout: toolsCallTimeout,
	}
}

// Routes 返回 MCP 面的路由（GET 不注册，由 go-zero 自动回 405 + Allow，
// 符合 Streamable HTTP 规范对 GET 流的可选性）。
func (p *Plane) Routes() []rest.Route {
	return []rest.Route{
		{Method: http.MethodPost, Path: "/mcp", Handler: p.unifiedPost},
		{Method: http.MethodDelete, Path: "/mcp", Handler: p.unifiedDelete},
		{Method: http.MethodPost, Path: "/mcp/:server", Handler: p.directPost},
		{Method: http.MethodDelete, Path: "/mcp/:server", Handler: p.directDelete},
	}
}

func (p *Plane) unifiedPost(w http.ResponseWriter, r *http.Request) {
	p.ServePost(w, r, "")
}

func (p *Plane) unifiedDelete(w http.ResponseWriter, r *http.Request) {
	p.ServeDelete(w, r, "")
}

func (p *Plane) directPost(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["server"]
	if !ok {
		http.Error(w, "missing server name", http.StatusBadRequest)
		return
	}
	p.ServePost(w, r, name)
}

func (p *Plane) directDelete(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["server"]
	if !ok {
		http.Error(w, "missing server name", http.StatusBadRequest)
		return
	}
	p.ServeDelete(w, r, name)
}

// NewAdmin 组装管理 API。
func NewAdmin(reg registry.Registry, mgr *UpstreamManager, token string, probeTimeout time.Duration) *Admin {
	return &Admin{Reg: reg, Mgr: mgr, Token: token, ProbeTimeout: probeTimeout}
}

// AdminRoutes 返回管理 API 的路由。
func (a *Admin) AdminRoutes() []rest.Route {
	return []rest.Route{
		{Method: http.MethodPost, Path: "/_admin/mcp-servers", Handler: a.HandleRegister},
		{Method: http.MethodDelete, Path: "/_admin/mcp-servers/:server", Handler: a.deregister},
		{Method: http.MethodDelete, Path: "/_admin/mcp-servers/:server/:instance", Handler: a.deregisterInstance},
		{Method: http.MethodPost, Path: "/_admin/mcp-servers/:server/heartbeat", Handler: a.heartbeat},
		{Method: http.MethodDelete, Path: "/_admin/mcp-sessions/:id", Handler: a.kickSession},
	}
}

func (a *Admin) deregister(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["server"]
	if !ok {
		http.Error(w, "missing server name", http.StatusBadRequest)
		return
	}
	a.HandleDeregister(w, r, name)
}

func (a *Admin) deregisterInstance(w http.ResponseWriter, r *http.Request) {
	vars := pathvar.Vars(r)
	name, ok := vars["server"]
	instanceID, idOK := vars["instance"]
	if !ok || !idOK {
		http.Error(w, "missing server or instance id", http.StatusBadRequest)
		return
	}
	a.HandleDeregisterInstance(w, r, name, instanceID)
}

func (a *Admin) kickSession(w http.ResponseWriter, r *http.Request) {
	id, ok := pathvar.Vars(r)["id"]
	if !ok {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}
	a.HandleKickSession(w, r, id)
}

func (a *Admin) heartbeat(w http.ResponseWriter, r *http.Request) {
	name, ok := pathvar.Vars(r)["server"]
	if !ok {
		http.Error(w, "missing server name", http.StatusBadRequest)
		return
	}
	a.HandleHeartbeat(w, r, name)
}
