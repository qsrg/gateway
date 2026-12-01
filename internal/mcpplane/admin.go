package mcpplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/zeromicro/go-zero/core/logx"

	"github.com/qsrg/gateway/internal/obs"
	"github.com/qsrg/gateway/internal/registry"
)

// Admin 是 MCP 服务实例注册的管理逻辑。/_admin 与控制台共用 Do* 实现。
type Admin struct {
	Reg          registry.Registry
	Mgr          *UpstreamManager
	Token        string
	ProbeTimeout time.Duration
	Obs          obs.Store
	Instance     string
	Sessions     *SessionStore
}

func (a *Admin) authorized(r *http.Request) bool {
	const fake = "not-a-real-token"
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

func validateInfo(info registry.ServerInfo) error {
	if err := registry.ValidateName(info.Name); err != nil {
		return err
	}
	if err := registry.ValidateInstanceID(info.InstanceID); err != nil {
		return err
	}
	u, err := url.Parse(info.URL)
	if err != nil {
		return fmt.Errorf("invalid url: %v", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url must be absolute http(s)://host:port")
	}
	return nil
}

func instanceTarget(info registry.ServerInfo) string {
	return info.Name + "/" + info.InstanceID
}

func (a *Admin) audit(action, sourceIP, target, detail string, ok bool, cause error) {
	if a.Obs == nil {
		return
	}
	rec := obs.AuditRecord{CreatedAt: time.Now(), Instance: a.Instance, SourceIP: sourceIP, Action: action, Target: target, Detail: detail, OK: ok}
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

// DoRegister 注册一个实例；同服务其他实例不冲突，同实例重复注册返回 409。
func (a *Admin) DoRegister(ctx context.Context, sourceIP string, info registry.ServerInfo) (int, map[string]any) {
	if err := validateInfo(info); err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	if a.Reg.InstanceExists(info.Name, info.InstanceID) {
		return fail(http.StatusConflict, "mcp instance already registered: "+instanceTarget(info))
	}
	if _, err := a.Mgr.ListAllTools(ctx, info, a.ProbeTimeout); err != nil {
		a.audit("register", sourceIP, instanceTarget(info), info.URL, false, err)
		return fail(http.StatusBadGateway, "cannot reach mcp instance "+instanceTarget(info)+": "+err.Error())
	}
	if err := a.Reg.Register(ctx, info); err != nil {
		a.audit("register", sourceIP, instanceTarget(info), info.URL, false, err)
		return fail(http.StatusInternalServerError, "register failed: "+err.Error())
	}
	logx.Infof("[admin] mcp instance registered: %s -> %s", instanceTarget(info), info.URL)
	a.audit("register", sourceIP, instanceTarget(info), info.URL, true, nil)
	return http.StatusCreated, map[string]any{"ok": true, "name": info.Name, "instanceId": info.InstanceID}
}

// DoDeregister 注销服务全部实例。
func (a *Admin) DoDeregister(ctx context.Context, sourceIP, name string) (int, map[string]any) {
	if !a.Reg.Exists(name) {
		return fail(http.StatusNotFound, "mcp server not registered: "+name)
	}
	if err := a.Reg.Deregister(ctx, name); err != nil {
		a.audit("deregister", sourceIP, name, "all instances", false, err)
		return fail(http.StatusInternalServerError, "deregister failed: "+err.Error())
	}
	a.audit("deregister", sourceIP, name, "all instances", true, nil)
	return http.StatusOK, map[string]any{"ok": true}
}

// DoDeregisterInstance 只注销指定实例。
func (a *Admin) DoDeregisterInstance(ctx context.Context, sourceIP, name, instanceID string) (int, map[string]any) {
	if !a.Reg.InstanceExists(name, instanceID) {
		return fail(http.StatusNotFound, "mcp instance not registered: "+name+"/"+instanceID)
	}
	target := name + "/" + instanceID
	if err := a.Reg.DeregisterInstance(ctx, name, instanceID); err != nil {
		a.audit("deregister", sourceIP, target, "", false, err)
		return fail(http.StatusInternalServerError, "deregister failed: "+err.Error())
	}
	a.audit("deregister", sourceIP, target, "", true, nil)
	return http.StatusOK, map[string]any{"ok": true}
}

// DoHeartbeat 刷新指定实例 lease；过期后重建会留下恢复审计，正常续约不刷屏。
func (a *Admin) DoHeartbeat(ctx context.Context, sourceIP string, info registry.ServerInfo) (int, map[string]any) {
	if err := validateInfo(info); err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	recovering := !a.Reg.InstanceExists(info.Name, info.InstanceID)
	if err := a.Reg.Register(ctx, info); err != nil {
		return fail(http.StatusInternalServerError, "heartbeat failed: "+err.Error())
	}
	if recovering {
		a.audit("heartbeat_recover", sourceIP, instanceTarget(info), info.URL, true, nil)
	}
	return http.StatusOK, map[string]any{"ok": true}
}

func decodeInfo(w http.ResponseWriter, r *http.Request) (registry.ServerInfo, error) {
	var info registry.ServerInfo
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&info)
	return info, err
}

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

func (a *Admin) HandleDeregister(w http.ResponseWriter, r *http.Request, name string) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	status, body := a.DoDeregister(r.Context(), obs.ClientIP(r), name)
	a.writeJSON(w, status, body)
}

func (a *Admin) HandleDeregisterInstance(w http.ResponseWriter, r *http.Request, name, instanceID string) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	status, body := a.DoDeregisterInstance(r.Context(), obs.ClientIP(r), name, instanceID)
	a.writeJSON(w, status, body)
}

// HandleKickSession 关闭 owner 实例上的会话。路径与请求头必须携带同一会话 ID，
// 让前置 LB 使用与 MCP 数据面相同的一致性哈希定位 owner。
func (a *Admin) HandleKickSession(w http.ResponseWriter, r *http.Request, id string) {
	if !a.authorized(r) {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid register token"})
		return
	}
	if r.Header.Get("Mcp-Session-Id") != id {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Mcp-Session-Id header must match path session id"})
		return
	}
	if a.Sessions == nil || !a.Sessions.Delete(id) {
		a.writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found on owner instance"})
		return
	}
	a.audit("session_kick", obs.ClientIP(r), id, "", true, nil)
	a.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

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
