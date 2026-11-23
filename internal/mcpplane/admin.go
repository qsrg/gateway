package mcpplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/zeromicro/go-zero/core/logx"

	"gateway/internal/obs"
	"gateway/internal/registry"
)

// Admin 是 MCP Server 动态注册的管理逻辑（ADR-0002）。
// 两个入口共用同一套逻辑：/_admin（机器，X-Register-Token）与控制台（/_console/api，免鉴权）。
type Admin struct {
	Reg          registry.Registry
	Mgr          *UpstreamManager
	Token        string
	ProbeTimeout time.Duration // 注册时工具冲突检查的探测超时
	Obs          obs.Store     // 审计；nil 时跳过
	Instance     string
}

func (a *Admin) authorized(r *http.Request) bool {
	const fake = "not-a-real-token" // 保证比较长度不泄露
	got := r.Header.Get("X-Register-Token")
	if got == "" {
		got = fake
	}
	return subtleEqual(got, a.Token) && got != fake
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

func (a *Admin) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// validateInfo 校验注册体：名称字符集、URL scheme。
func validateInfo(info registry.ServerInfo) error {
	if err := registry.ValidateName(info.Name); err != nil {
		return err
	}
	u, err := url.Parse(info.URL)
	if err != nil {
		return fmt.Errorf("invalid url: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("url scheme must be http or https, got %q", u.Scheme)
	}
	return nil
}

func (a *Admin) audit(action, sourceIP, target, detail string, ok bool, cause error) {
	if a.Obs == nil {
		return
	}
	rec := obs.AuditRecord{
		CreatedAt: time.Now(),
		Instance:  a.Instance,
		SourceIP:  sourceIP,
		Action:    action,
		Target:    target,
		Detail:    detail,
		OK:        ok,
	}
	if cause != nil {
		rec.Error = cause.Error()
	}
	if err := a.Obs.Audit(rec); err != nil {
		logx.Errorf("[admin] audit %s %s failed: %v", action, target, err)
	}
}

func fail(status int, msg string) (int, map[string]any) {
	return status, map[string]any{"error": msg}
}

// DoRegister 执行注册（无鉴权检查，两个入口共用）。
// 409 的两种情况：同名已注册；工具全名冲突（后注册者被拒绝，设计共识 Q6）。
func (a *Admin) DoRegister(ctx context.Context, sourceIP string, info registry.ServerInfo) (int, map[string]any) {
	if err := validateInfo(info); err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	if a.Reg.Exists(info.Name) {
		return fail(http.StatusConflict, "mcp server already registered: "+info.Name)
	}

	// 工具冲突检查：新 server 必须可达（502），已注册 server 不可达则跳过其检查。
	newTools, err := a.Mgr.ListAllTools(ctx, info, a.ProbeTimeout)
	if err != nil {
		a.audit("register", sourceIP, info.Name, info.URL, false, err)
		return fail(http.StatusBadGateway, "cannot reach mcp server "+info.Name+": "+err.Error())
	}
	existing := a.existingToolNames(ctx)
	for _, t := range newTools {
		full := info.Name + nsSep + t.Name
		if existing[full] {
			err := fmt.Errorf("tool name conflict: %s", full)
			a.audit("register", sourceIP, info.Name, info.URL, false, err)
			return fail(http.StatusConflict, err.Error()+" (newly registered server is rejected)")
		}
	}

	if err := a.Reg.Register(ctx, info); err != nil {
		a.audit("register", sourceIP, info.Name, info.URL, false, err)
		return fail(http.StatusInternalServerError, "register failed: "+err.Error())
	}
	logx.Infof("[admin] mcp server registered: %s -> %s", info.Name, info.URL)
	a.audit("register", sourceIP, info.Name, info.URL, true, nil)
	return http.StatusCreated, map[string]any{"ok": true, "name": info.Name}
}

// existingToolNames 拉取所有已注册 server 的工具全名集合；失败的 server 跳过。
func (a *Admin) existingToolNames(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	for name, info := range a.Reg.Snapshot() {
		tools, err := a.Mgr.ListAllTools(ctx, info, a.ProbeTimeout)
		if err != nil {
			logx.Errorf("[admin] conflict check: cannot list tools of %s: %v", name, err)
			continue
		}
		for _, t := range tools {
			out[name+nsSep+t.Name] = true
		}
	}
	return out
}

// DoDeregister 执行注销（无鉴权检查，两个入口共用）。
func (a *Admin) DoDeregister(ctx context.Context, sourceIP, name string) (int, map[string]any) {
	if !a.Reg.Exists(name) {
		return fail(http.StatusNotFound, "mcp server not registered: "+name)
	}
	if err := a.Reg.Deregister(ctx, name); err != nil {
		a.audit("deregister", sourceIP, name, "", false, err)
		return fail(http.StatusInternalServerError, "deregister failed: "+err.Error())
	}
	logx.Infof("[admin] mcp server deregistered: %s", name)
	a.audit("deregister", sourceIP, name, "", true, nil)
	return http.StatusOK, map[string]any{"ok": true}
}

// DoHeartbeat 执行心跳（无鉴权检查）：重放注册体（幂等 upsert，刷新 lease）。
// lease 过期后心跳重建注册会留下 heartbeat_recover 审计；正常续约不记审计（避免刷屏）。
func (a *Admin) DoHeartbeat(ctx context.Context, sourceIP string, info registry.ServerInfo) (int, map[string]any) {
	if err := validateInfo(info); err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	recovering := !a.Reg.Exists(info.Name)
	if err := a.Reg.Register(ctx, info); err != nil {
		return fail(http.StatusInternalServerError, "heartbeat failed: "+err.Error())
	}
	if recovering {
		logx.Infof("[admin] mcp server recovered by heartbeat: %s", info.Name)
		a.audit("heartbeat_recover", sourceIP, info.Name, info.URL, true, nil)
	}
	return http.StatusOK, map[string]any{"ok": true}
}

// decodeInfo 解析并限制注册体大小。
func decodeInfo(w http.ResponseWriter, r *http.Request) (registry.ServerInfo, error) {
	var info registry.ServerInfo
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&info)
	return info, err
}

// ---- /_admin 入口（机器通道，token 鉴权）----

// HandleRegister POST /_admin/mcp-servers
func (a *Admin) HandleRegister(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	info, err := decodeInfo(w, r)
	if err != nil {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body: " + err.Error()})
		return
	}
	status, body := a.DoRegister(r.Context(), obs.ClientIP(r), info)
	a.writeJSON(w, status, body)
}

// HandleDeregister DELETE /_admin/mcp-servers/{server}
func (a *Admin) HandleDeregister(w http.ResponseWriter, r *http.Request, name string) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	status, body := a.DoDeregister(r.Context(), obs.ClientIP(r), name)
	a.writeJSON(w, status, body)
}

// HandleHeartbeat POST /_admin/mcp-servers/{server}/heartbeat
func (a *Admin) HandleHeartbeat(w http.ResponseWriter, r *http.Request, name string) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	info, err := decodeInfo(w, r)
	if err != nil {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body: " + err.Error()})
		return
	}
	if info.Name != name {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("body name %q does not match path %q", info.Name, name)})
		return
	}
	status, body := a.DoHeartbeat(r.Context(), obs.ClientIP(r), info)
	a.writeJSON(w, status, body)
}
