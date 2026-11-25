package discovery

import (
	"testing"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func TestValidateServiceIDAndAddress(t *testing.T) {
	for _, id := range []string{"user-api", "a", "order-2"} {
		if err := ValidateServiceID(id); err != nil {
			t.Fatalf("%s should be valid: %v", id, err)
		}
	}
	for _, id := range []string{"", "User", "user_api", "user.api", "-user", "user-", "user/api"} {
		if err := ValidateServiceID(id); err == nil {
			t.Fatalf("%q should be invalid", id)
		}
	}
	for _, address := range []string{"10.0.0.12:8081", "127.0.0.1:80", "[::1]:8080", "user-api:8080"} {
		if _, ok := ValidateAddress(address); !ok {
			t.Fatalf("%s should be valid", address)
		}
	}
	for _, address := range []string{"", "http://10.0.0.1:80", "10.0.0.1", "10.0.0.1:0", "host:99999", "a:80/path", "bad host:8081"} {
		if _, ok := ValidateAddress(address); ok {
			t.Fatalf("%q should be invalid", address)
		}
	}
}

func TestRegistryEventsAndInvalidData(t *testing.T) {
	d := NewMemory()
	d.prefix = "/api-services"
	put := func(key, value string) {
		d.applyEvent(&clientv3.Event{Type: clientv3.EventTypePut, Kv: &mvccpb.KeyValue{Key: []byte(key), Value: []byte(value)}})
	}
	put("/api-services/user-api/2", "10.0.0.2:8081")
	put("/api-services/user-api/1", "10.0.0.1:8081")
	put("/api-services/order-api/1", "10.0.0.3:8082")
	if got := d.Resolve("user-api", "http"); len(got) != 2 || got[0] != "http://10.0.0.1:8081" {
		t.Fatalf("Resolve = %v", got)
	}
	if got := d.Services(); len(got) != 2 || got[0].ID != "order-api" {
		t.Fatalf("Services = %+v", got)
	}

	// 非法 key/value 不进入实例池；合法实例上的非法更新会移除旧值。
	put("/api-services/user-api", "10.0.0.9:8081")
	put("/api-services/user-api/3", "https://10.0.0.4:443")
	put("/api-services/user-api/1", "not-an-address")
	if got := d.Resolve("user-api", "http"); len(got) != 1 || got[0] != "http://10.0.0.2:8081" {
		t.Fatalf("after invalid data Resolve = %v", got)
	}

	d.applyEvent(&clientv3.Event{Type: clientv3.EventTypeDelete, Kv: &mvccpb.KeyValue{Key: []byte("/api-services/user-api/2")}})
	if got := d.Resolve("user-api", "http"); len(got) != 0 {
		t.Fatalf("after delete Resolve = %v", got)
	}
	if got := d.Services(); len(got) != 1 || got[0].ID != "order-api" {
		t.Fatalf("empty service should disappear: %+v", got)
	}
}
