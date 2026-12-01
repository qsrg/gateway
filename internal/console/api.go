// Package console 提供内嵌控制台：/_console/api/* 后端接口与 /_console 静态页面。
// 鉴权模型见 ADR-0003：控制台免鉴权（信任内网），/_admin 机器通道保留 token。
package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/logx"

	"github.com/qsrg/gateway/internal/apiplane"
	"github.com/qsrg/gateway/internal/discovery"
	"github.com/qsrg/gateway/internal/mcpplane"
	"github.com/qsrg/gateway/internal/obs"
	"github.com/qsrg/gateway/internal/registry"
	"github.com/qsrg/gateway/internal/sessiondir"
)

// API 是控制台后端。所有写操作复用 mcpplane.Admin 的核心逻辑（Do*），不带 token。
type API struct {
	Reg       registry.Registry
	Mgr       *mcpplane.UpstreamManager
	Admin     *mcpplane.Admin
	Sessions  *mcpplane.SessionStore
	Store     obs.Store
	APIPlane  *apiplane.Plane
	Discovery *discovery.Registry
	Directory *sessiondir.Directory
	Instance  string
	Version   string
	StartedAt time.Time
	LogDir    string
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// HandleStatus GET /_console/api/status
func (a *API) HandleStatus(w http.ResponseWriter, r *http.Request) {
	flushFailures, lastFlushErr := a.Store.FlushHealth()
	apiServices := 0
	if a.Discovery != nil {
		apiServices = len(a.Discovery.Services())
	}
	sessionCount := len(a.Sessions.List())
	if a.Directory != nil {
		sessionCount = len(a.Directory.List())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance":       a.Instance,
		"version":        a.Version,
		"startedAt":      a.StartedAt,
		"uptimeSec":      int(time.Since(a.StartedAt).Seconds()),
		"servers":        len(a.Reg.Snapshot()),
		"sessions":       sessionCount,
		"apiServices":    apiServices,
		"droppedCalls":   a.Store.DroppedCalls(),
		"flushFailures":  flushFailures,
		"lastFlushError": lastFlushErr,
	})
}

type serverInstanceView struct {
	InstanceID  string            `json:"instanceId"`
	URL         string            `json:"url"`
	AuthHeaders map[string]string `json:"authHeaders,omitempty"`
	LastSeen    *time.Time        `json:"lastSeen"`
}

type serverView struct {
	Name      string               `json:"name"`
	Instances []serverInstanceView `json:"instances"`
}

// HandleServers GET /_console/api/servers
// 返回服务/实例二维视图；authHeaders 的值打码。
func (a *API) HandleServers(w http.ResponseWriter, r *http.Request) {
	snap := a.Reg.Snapshot()
	out := make([]serverView, 0, len(snap))
	for name, infos := range snap {
		view := serverView{Name: name, Instances: make([]serverInstanceView, 0, len(infos))}
		for _, info := range infos {
			inst := serverInstanceView{InstanceID: info.InstanceID, URL: info.URL}
			if len(info.AuthHeaders) > 0 {
				inst.AuthHeaders = make(map[string]string, len(info.AuthHeaders))
				for k := range info.AuthHeaders {
					inst.AuthHeaders[k] = "***"
				}
			}
			if ts, ok := a.Reg.LastSeen(name, info.InstanceID); ok {
				inst.LastSeen = &ts
			}
			view.Instances = append(view.Instances, inst)
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

// HandleServerTools GET /_console/api/servers/{name}/tools
func (a *API) HandleServerTools(w http.ResponseWriter, r *http.Request, name string) {
	instances := a.Reg.Snapshot()[name]
	if len(instances) == 0 {
		writeErr(w, http.StatusNotFound, "mcp server not registered: "+name)
		return
	}
	// 同服务副本应提供相同工具集；任选一个健康注册实例探测即可。
	info := instances[0]
	tools, err := a.Mgr.ListAllTools(r.Context(), info, 5*time.Second)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "cannot list tools of "+name+": "+err.Error())
		return
	}
	type toolView struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	out := make([]toolView, 0, len(tools))
	for _, t := range tools {
		out = append(out, toolView{Name: t.Name, Description: t.Description})
	}
	writeJSON(w, http.StatusOK, out)
}

// HandleRegister POST /_console/api/servers
func (a *API) HandleRegister(w http.ResponseWriter, r *http.Request) {
	var info registry.ServerInfo
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&info); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	status, body := a.Admin.DoRegister(r.Context(), obs.ClientIP(r), info)
	writeJSON(w, status, body)
}

// HandleDeregister DELETE /_console/api/servers/{name}
func (a *API) HandleDeregister(w http.ResponseWriter, r *http.Request, name string) {
	status, body := a.Admin.DoDeregister(r.Context(), obs.ClientIP(r), name)
	writeJSON(w, status, body)
}

// HandleDeregisterInstance DELETE /_console/api/servers/{name}/{instance}
func (a *API) HandleDeregisterInstance(w http.ResponseWriter, r *http.Request, name, instanceID string) {
	status, body := a.Admin.DoDeregisterInstance(r.Context(), obs.ClientIP(r), name, instanceID)
	writeJSON(w, status, body)
}

// HandleSessions GET /_console/api/sessions
// 配置目录后返回全局会话；无目录时保留当前实例列表。
func (a *API) HandleSessions(w http.ResponseWriter, r *http.Request) {
	if a.Directory != nil {
		writeJSON(w, http.StatusOK, a.Directory.List())
		return
	}
	writeJSON(w, http.StatusOK, a.Sessions.List())
}

// HandleKickSession DELETE /_console/api/sessions/{id}
// 前置 LB 通过同一会话头把请求定位到 owner；目录只负责展示，不负责转发。
func (a *API) HandleKickSession(w http.ResponseWriter, r *http.Request, id string) {
	if r.Header.Get("Mcp-Session-Id") != id {
		writeErr(w, http.StatusBadRequest, "Mcp-Session-Id header must match path session id")
		return
	}
	if !a.Sessions.Delete(id) {
		writeErr(w, http.StatusNotFound, "session not found: "+id)
		return
	}
	logx.Infof("[console] session kicked: %s", id)
	if a.Store != nil {
		_ = a.Store.Audit(obs.AuditRecord{
			CreatedAt: time.Now(),
			Instance:  a.Instance,
			SourceIP:  obs.ClientIP(r),
			Action:    "session_kick",
			Target:    id,
			OK:        true,
		})
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// HandleRoutes GET /_console/api/routes
func (a *API) HandleRoutes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.APIPlane.Status())
}

type apiServiceView struct {
	ID        string               `json:"id"`
	Instances []discovery.Instance `json:"instances"`
	Routes    []string             `json:"routes"`
}

// HandleAPIServices GET /_console/api/api-services
// 展示所有注册服务，并补充显式路由引用；被显式路由引用但已无实例的服务也保留显示。
func (a *API) HandleAPIServices(w http.ResponseWriter, r *http.Request) {
	byID := make(map[string]apiServiceView)
	if a.Discovery != nil {
		for _, svc := range a.Discovery.Services() {
			byID[svc.ID] = apiServiceView{ID: svc.ID, Instances: svc.Instances, Routes: []string{}}
		}
	}
	status := a.APIPlane.Status()
	for _, rule := range status.Routes {
		if rule.Service == "" {
			continue
		}
		view, ok := byID[rule.Service]
		if !ok {
			view = apiServiceView{ID: rule.Service, Instances: []discovery.Instance{}, Routes: []string{}}
		}
		view.Routes = append(view.Routes, rule.Prefix)
		byID[rule.Service] = view
	}
	for id, view := range byID {
		autoPrefix := status.AutoPrefix + "/" + id
		overridden := false
		for _, rule := range status.Routes {
			if routeCovers(rule.Prefix, autoPrefix) {
				overridden = true
				break
			}
		}
		if !overridden {
			view.Routes = append(view.Routes, autoPrefix+"/**（自动）")
		}
		byID[id] = view
	}
	out := make([]apiServiceView, 0, len(byID))
	for _, view := range byID {
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, http.StatusOK, out)
}

// routeCovers 与 apiplane 的前缀语义一致：显式 /api 会覆盖 /api/user-api 自动路由。
func routeCovers(explicitPrefix, autoPrefix string) bool {
	if explicitPrefix == "/" {
		return true
	}
	return autoPrefix == explicitPrefix || strings.HasPrefix(autoPrefix, explicitPrefix+"/")
}

// parseQuery 从 URL query 解析分页/过滤参数。
func parseQuery(r *http.Request) obs.Query {
	q := r.URL.Query()
	out := obs.Query{
		Plane:    q.Get("plane"),
		Target:   q.Get("target"),
		Action:   q.Get("action"),
		Instance: q.Get("instance"),
		Status:   q.Get("status"),
	}
	out.Page, _ = strconv.Atoi(q.Get("page"))
	out.PageSize, _ = strconv.Atoi(q.Get("pageSize"))
	for _, f := range []struct {
		key string
		dst *time.Time
	}{{"from", &out.From}, {"to", &out.To}} {
		if v := q.Get(f.key); v != "" {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				*f.dst = t
			}
		}
	}
	return out
}

// HandleCalls GET /_console/api/calls
func (a *API) HandleCalls(w http.ResponseWriter, r *http.Request) {
	page, err := a.Store.QueryCalls(parseQuery(r))
	if err != nil {
		if errors.Is(err, obs.ErrNoStorage) {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// HandleAudits GET /_console/api/audits
func (a *API) HandleAudits(w http.ResponseWriter, r *http.Request) {
	page, err := a.Store.QueryAudits(parseQuery(r))
	if err != nil {
		if errors.Is(err, obs.ErrNoStorage) {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// logFiles 是允许 tail 的日志文件白名单（logx 按类型分文件）。
var logFiles = map[string]bool{
	"access": true, "error": true, "severe": true, "slow": true, "stat": true,
}

// HandleLogs GET /_console/api/logs?file=access&lines=200&level=error
func (a *API) HandleLogs(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("file")
	if file == "" {
		file = "access"
	}
	if !logFiles[file] {
		writeErr(w, http.StatusBadRequest, "file must be one of access/error/severe/slow/stat")
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if lines < 1 || lines > 2000 {
		lines = 200
	}
	level := r.URL.Query().Get("level")
	path := filepath.Join(a.LogDir, file+".log")
	content, err := readTail(path, 1<<20)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"file": file, "lines": []string{}})
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if level != "" && !strings.Contains(line, `"level":"`+level+`"`) {
			continue
		}
		out = append(out, line)
	}
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	if out == nil {
		out = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": file, "lines": out})
}

// readTail 读文件末尾至多 n 字节（避免大文件全量读入）。
func readTail(path string, n int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	offset := st.Size() - n
	if offset < 0 {
		offset = 0
	}
	buf := make([]byte, st.Size()-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && len(buf) > 0 {
		return "", err
	}
	content := string(buf)
	if offset > 0 {
		// 评审 #9/#3：offset 恰好在行首（前一字节是换行）时首行完整，保留；
		// 否则丢弃从文件中部切入的残缺首行。
		var prev [1]byte
		_, prevErr := f.ReadAt(prev[:], offset-1)
		atLineStart := prevErr == nil && prev[0] == '\n'
		if !atLineStart {
			if idx := strings.IndexByte(content, '\n'); idx >= 0 {
				content = content[idx+1:]
			} else {
				content = ""
			}
		}
	}
	return content, nil
}
