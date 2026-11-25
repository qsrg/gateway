package apireg

import "testing"

func TestRegisterValidation(t *testing.T) {
	base := Config{Endpoints: []string{"127.0.0.1:1"}, ServiceID: "user-api", Address: "127.0.0.1:8080"}
	for name, mutate := range map[string]func(*Config){
		"no endpoints":    func(c *Config) { c.Endpoints = nil },
		"bad service":     func(c *Config) { c.ServiceID = "Bad_Service" },
		"scheme in value": func(c *Config) { c.Address = "http://127.0.0.1:8080" },
		"missing port":    func(c *Config) { c.Address = "127.0.0.1" },
		"invalid host":    func(c *Config) { c.Address = "bad host:8080" },
	} {
		cfg := base
		mutate(&cfg)
		if _, err := Register(cfg); err == nil {
			t.Fatalf("%s should fail validation", name)
		}
	}
}
