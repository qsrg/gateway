package mcpplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zeromicro/go-zero/core/logx"

	"github.com/qsrg/gateway/internal/obs"
	"github.com/qsrg/gateway/internal/registry"
)

// 网关自定义 JSON-RPC 错误码（-32000 区间，避开 MCP/JSON-RPC 标准码）。
const (
	errCodeGateway = -32001 // 网关自身故障：上游不可达/超时/server 未注册
)

const (
	nsSep        = "__"
	maxListPages = 10
)

var supportedProtocolVersions = map[string]bool{
	"2025-03-26": true,
	"2025-06-18": true,
	"2025-11-25": true,
	"2026-07-28": true,
}

const latestProtocolVersion = "2026-07-28"

// Plane 实现 MCP 面的三个入口：统一聚合端点 /mcp、直连端点 /mcp/{server}、
// 会话删除。协议下游侧为受限实现（initialize / notifications / ping /
// tools/list / tools/call，POST 直接回 application/json，GET 流 405），
// 上游侧完整走 go-sdk 客户端。
type Plane struct {
	Reg              registry.Registry
	Mgr              *UpstreamManager
	Store            *SessionStore
	Version          string
	MaxBody          int64
	ToolsListTimeout time.Duration
	ToolsCallTimeout time.Duration
	Obs              obs.Store // 调用信息采集；nil 时跳过
	Instance         string
}

// JSON-RPC 2.0 线格式（下游侧只解析这三样）。
type wireRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type wireResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *wireError      `json:"error,omitempty"`
}

type wireError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func writeResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeRPC(w, &wireResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func writeErr(w http.ResponseWriter, id json.RawMessage, code int, msg string, data json.RawMessage) {
	writeRPC(w, &wireResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &wireError{Code: code, Message: msg, Data: data},
	})
}

func writeRPC(w http.ResponseWriter, resp *wireResponse) {
	if resp.ID == nil {
		resp.ID = json.RawMessage("null")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// scope 为空 = 聚合端点；非空 = 直连端点的 server 名。
func (p *Plane) ServePost(w http.ResponseWriter, r *http.Request, scope string) {
	w.Header().Set("X-Gateway-Instance", p.Instance)
	ct := r.Header.Get("Content-Type")
	if ct != "" && !strings.Contains(ct, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, p.MaxBody))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	var req wireRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Method == "" {
		// 数组（批量请求）会落到这里：MVP 不支持批处理。
		writeErr(w, nil, jsonrpc.CodeParseError, "request must be a single JSON-RPC object", nil)
		return
	}

	// 通知（无 id）：按规范回 202，不产生响应体。
	if isNotification(req.ID) {
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		// 其余通知一律忽略（MVP 不处理 cancellation / progress 等）。
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if req.Method == "initialize" {
		p.handleInitialize(w, r, &req, scope)
		return
	}

	// initialize 之后的方法都要求有效会话。
	sid := r.Header.Get("Mcp-Session-Id")
	sess, ok := p.Store.Get(sid)
	if sid == "" || !ok || !scopeMatches(sess, scope) {
		w.WriteHeader(http.StatusNotFound)
		writeErr(w, req.ID, errCodeGateway, "session not found (initialize first)", nil)
		return
	}
	// 标记在途请求：idle 清扫跳过此会话，避免长调用被误杀（评审 #6）。
	sess.beginRequest()
	defer sess.endRequest()

	switch req.Method {
	case "ping":
		writeResult(w, req.ID, struct{}{})
	case "tools/list":
		p.handleToolsList(w, r, &req, sess, scope)
	case "tools/call":
		p.handleToolsCall(w, r, &req, sess, scope)
	default:
		writeErr(w, req.ID, jsonrpc.CodeMethodNotFound, "method not supported: "+req.Method, nil)
	}
}

func (p *Plane) ServeDelete(w http.ResponseWriter, r *http.Request, scope string) {
	w.Header().Set("X-Gateway-Instance", p.Instance)
	sid := r.Header.Get("Mcp-Session-Id")
	sess, ok := p.Store.Get(sid)
	if sid == "" || !ok || !scopeMatches(sess, scope) {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	p.Store.Delete(sid) // 会关闭全部上游会话
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func scopeMatches(sess *agentSession, scope string) bool {
	return sess.scope == scope
}

func isNotification(id json.RawMessage) bool {
	return len(id) == 0 || string(id) == "null"
}

func (p *Plane) handleInitialize(w http.ResponseWriter, r *http.Request, req *wireRequest, scope string) {
	var params mcp.InitializeParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeErr(w, req.ID, jsonrpc.CodeInvalidParams, "invalid initialize params: "+err.Error(), nil)
			return
		}
	}
	version := params.ProtocolVersion
	if !supportedProtocolVersions[version] {
		version = latestProtocolVersion
	}
	sess := p.Store.Create(scope, r.Header.Get("X-Gateway-Session-Seed"))
	instructions := "MCP gateway (aggregation hub). Tool names are prefixed with the upstream server name using '__'."
	if scope != "" {
		instructions = "MCP gateway direct endpoint for server '" + scope + "'. Tools are unprefixed."
	}
	result := map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": "gateway", "title": "MCP Gateway", "version": p.Version},
		"instructions":    instructions,
	}
	w.Header().Set("Mcp-Session-Id", sess.id)
	writeResult(w, req.ID, result)
}

func (p *Plane) handleToolsList(w http.ResponseWriter, r *http.Request, req *wireRequest, sess *agentSession, scope string) {
	servers := p.Reg.Snapshot()
	type serviceRef struct {
		name      string
		instances []registry.ServerInfo
	}
	var services []serviceRef
	if scope == "" {
		for name, instances := range servers {
			if len(instances) > 0 {
				services = append(services, serviceRef{name: name, instances: instances})
			}
		}
	} else {
		instances := servers[scope]
		if len(instances) == 0 {
			writeErr(w, req.ID, errCodeGateway, "mcp server not registered: "+scope, nil)
			return
		}
		services = append(services, serviceRef{name: scope, instances: instances})
	}

	type serverTools struct {
		name  string
		tools []*mcp.Tool
	}
	results := make([]serverTools, len(services))
	var wg sync.WaitGroup
	for i, svc := range services {
		wg.Add(1)
		go func(i int, svc serviceRef) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), p.ToolsListTimeout)
			defer cancel()
			var tools []*mcp.Tool
			// 每个服务只访问当前会话绑定的一个实例，不让副本重复贡献工具。
			_, err := p.withUpstream(ctx, sess, svc.name, svc.instances, true, func(cs *mcp.ClientSession) error {
				var err error
				tools, err = listToolsPaged(ctx, cs)
				return err
			})
			if err != nil {
				logx.Errorf("[mcp] tools/list: list %s failed: %v", svc.name, err)
				return
			}
			results[i] = serverTools{name: svc.name, tools: tools}
		}(i, svc)
	}
	wg.Wait()

	var out []*mcp.Tool = []*mcp.Tool{}
	for _, st := range results {
		for _, t := range st.tools {
			if t == nil {
				continue
			}
			cp := *t
			if scope == "" {
				cp.Name = st.name + nsSep + t.Name
			}
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	// 不直接用 mcp.ListToolsResult：其内嵌 Cacheable 会序列化出 ttlMs/cacheScope 噪音字段。
	writeResult(w, req.ID, map[string]any{"tools": out})
}

func (p *Plane) handleToolsCall(w http.ResponseWriter, r *http.Request, req *wireRequest, sess *agentSession, scope string) {
	// 调用信息采集（obs 为 nil 时 recordCall 为空操作）。
	var (
		start   = time.Now()
		callOK  bool
		callErr string
	)
	var upstreamInstance string
	defer func() {
		if p.Obs != nil {
			p.Obs.RecordCall(obs.CallRecord{
				CreatedAt:        start,
				Instance:         p.Instance,
				Plane:            "mcp",
				SourceIP:         obs.ClientIP(r),
				SessionID:        sess.id,
				Target:           callTarget(req, scope),
				DurationMS:       time.Since(start).Milliseconds(),
				OK:               callOK,
				Error:            callErr,
				UpstreamInstance: upstreamInstance,
			})
		}
	}()

	var params mcp.CallToolParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			callErr = "invalid params: " + err.Error()
			writeErr(w, req.ID, jsonrpc.CodeInvalidParams, "invalid tools/call params: "+err.Error(), nil)
			return
		}
	}
	if params.Name == "" {
		callErr = "missing tool name"
		writeErr(w, req.ID, jsonrpc.CodeInvalidParams, "tools/call requires a tool name", nil)
		return
	}

	servers := p.Reg.Snapshot()
	var service string
	var instances []registry.ServerInfo
	var toolName string
	if scope != "" {
		instances = servers[scope]
		if len(instances) == 0 {
			callErr = "mcp server not registered: " + scope
			writeErr(w, req.ID, errCodeGateway, callErr, nil)
			return
		}
		service, toolName = scope, params.Name
	} else {
		// 命名空间路由：完整名 = <server>__<tool>。
		found := false
		for name, available := range servers {
			if after, ok := strings.CutPrefix(params.Name, name+nsSep); ok {
				service, instances, toolName, found = name, available, after, true
				break
			}
		}
		if !found {
			callErr = "no registered server matches tool: " + params.Name
			writeErr(w, req.ID, errCodeGateway, callErr, nil)
			return
		}
	}

	res, upstreamInstance, err := p.callToolHealed(r.Context(), sess, service, instances, toolName, params)
	if err != nil {
		callErr = err.Error()
		// 上游 JSON-RPC error 原样透传（设计共识 Q7）。
		var we *jsonrpc.Error
		if errors.As(err, &we) {
			writeErr(w, req.ID, int(we.Code), we.Message, we.Data)
			return
		}
		writeErr(w, req.ID, errCodeGateway, "call failed via "+service+"["+upstreamInstance+"]: "+err.Error(), nil)
		return
	}
	callOK = true
	writeResult(w, req.ID, res)
}

// callToolHealed 执行 tools/call，并返回实际选中的上游实例 ID。
// 传输错误只失效绑定供后续请求重连，不自动重放已发出的工具调用。
func (p *Plane) callToolHealed(ctx context.Context, sess *agentSession, service string, instances []registry.ServerInfo, toolName string, params mcp.CallToolParams) (*mcp.CallToolResult, string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.ToolsCallTimeout)
	defer cancel()
	var res *mcp.CallToolResult
	instanceID, err := p.withUpstream(ctx, sess, service, instances, false, func(cs *mcp.ClientSession) error {
		var err error
		res, err = cs.CallTool(ctx, &mcp.CallToolParams{
			Name:           toolName,
			Arguments:      params.Arguments,
			InputResponses: params.InputResponses,
			RequestState:   params.RequestState,
		})
		return err
	})
	return res, instanceID, err
}

// withUpstream 在当前会话绑定的服务实例上执行 fn，并返回实际选中的实例 ID。
// allowRetry 仅用于 tools/list 等只读操作；tools/call 传 false，传输失败只失效绑定，不自动重放。
func (p *Plane) withUpstream(ctx context.Context, sess *agentSession, service string, instances []registry.ServerInfo, allowRetry bool, fn func(*mcp.ClientSession) error) (string, error) {
	run := func() (string, *upstreamBinding, error) {
		before := sess.binding(service)
		info, cs, err := sess.upstreamForService(ctx, service, instances, p.Mgr)
		if err != nil {
			return info.InstanceID, before, err
		}
		// after 是本次调用实际使用的绑定；可能是刚建立的，也可能是复用的。
		after := sess.binding(service)
		return info.InstanceID, after, fn(cs)
	}
	instanceID, usedBinding, err := run()
	if err == nil || isProtocolError(err) || isCtxErr(err) || isLifecycleErr(err) {
		return instanceID, err
	}
	logx.Infof("[mcp] upstream session to %s[%s] broken (%v), invalidating binding", service, instanceID, err)
	// 只有 map 中仍是本次调用使用的绑定时才清理，避免误删并发新建绑定。
	sess.invalidateUpstreamIf(service, usedBinding)
	if !allowRetry {
		return instanceID, err
	}
	instanceID, _, err = run()
	return instanceID, err
}

func isProtocolError(err error) bool {
	var we *jsonrpc.Error
	return errors.As(err, &we)
}

func isCtxErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// callTarget 生成调用信息的 target：聚合模式保留完整工具名，直连模式标注 server 作用域。
func callTarget(req *wireRequest, scope string) string {
	var params struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(req.Params, &params)
	if scope != "" {
		return scope + nsSep + params.Name
	}
	return params.Name
}
