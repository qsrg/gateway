package config

import "github.com/zeromicro/go-zero/rest"

type EtcdConfig struct {
	Endpoints []string `json:"endpoints"`
	Prefix    string   `json:"prefix"`
}

type Timeouts struct {
	ConnectSec  int `json:"connectSec"`   // 上游会话建立超时
	ToolsListMs int `json:"toolsListMs"`  // tools/list 单个上游拉取超时
	ToolsCallS  int `json:"toolsCallSec"` // tools/call 转发超时
	ApiProxySec int `json:"apiProxySec"`  // 常规 API 转发超时
}

type Config struct {
	rest.RestConf
	Etcd              EtcdConfig `json:"etcd"`
	RegisterToken     string     `json:"registerToken"`
	LeaseTTL          int        `json:"leaseTTL"`
	RoutesFile        string     `json:"routesFile"`
	Timeouts          Timeouts   `json:"timeouts"`
	MaxBodyMB         int        `json:"maxBodyMB"`
	MySQLDSN          string     `json:"mysqlDSN,optional"`
	RetentionDays     int        `json:"retentionDays,optional"`
	SessionIdleMin    int        `json:"sessionIdleMin,optional"`
	APIRoutePrefix    string     `json:"apiRoutePrefix,optional"`
	APIRegistryPrefix string     `json:"apiRegistryPrefix,optional"`
	APIUpstreamScheme string     `json:"apiUpstreamScheme,optional"`
}

// SetDefaults 填充 MVP 定案的默认参数（见设计共识）。
func (c *Config) SetDefaults() {
	if c.Etcd.Prefix == "" {
		c.Etcd.Prefix = "/mcp-gateway/servers"
	}
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 60
	}
	if c.RoutesFile == "" {
		c.RoutesFile = "routes.yaml"
	}
	if c.Timeouts.ConnectSec <= 0 {
		c.Timeouts.ConnectSec = 5
	}
	if c.Timeouts.ToolsListMs <= 0 {
		c.Timeouts.ToolsListMs = 3000
	}
	if c.Timeouts.ToolsCallS <= 0 {
		c.Timeouts.ToolsCallS = 30
	}
	if c.Timeouts.ApiProxySec <= 0 {
		c.Timeouts.ApiProxySec = 15
	}
	if c.MaxBodyMB <= 0 {
		c.MaxBodyMB = 4
	}
	if c.RetentionDays <= 0 {
		c.RetentionDays = 7
	}
	if c.SessionIdleMin <= 0 {
		c.SessionIdleMin = 30
	}
	if c.APIRoutePrefix == "" {
		c.APIRoutePrefix = "/api"
	}
	if c.APIRegistryPrefix == "" {
		c.APIRegistryPrefix = "/api-services"
	}
	if c.APIUpstreamScheme == "" {
		c.APIUpstreamScheme = "http"
	}
}
