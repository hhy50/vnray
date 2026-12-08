package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

// TestClientConfigKeepsServerConfigShape 固定 server_config 列的 JSON 形状：下发给客户端的
// 两项与仅服务端的两项必须同层平铺。内嵌改成具名字段会让旧行静默丢配置，这条测试拦住它。
func TestClientConfigKeepsServerConfigShape(t *testing.T) {
	raw := `{"log_level":"warn","concurrency":5,"custom_hosts":[{"domain":"a.b","ip":"1.2.3.4"}],` +
		`"ip_maps":[{"from":"10.*.*.*","to":"192.168.*.*"}],"unknown":1}`
	c := ParseClientConfig(raw)
	if c.LogLevel != "warn" || c.Concurrency != 5 ||
		len(c.CustomHosts) != 1 || c.CustomHosts[0].IP != "1.2.3.4" ||
		len(c.IPMaps) != 1 || c.IPMaps[0].To != "192.168.*.*" {
		t.Fatalf("parse: %+v", c)
	}

	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var shape map[string]any
	if err := json.Unmarshal(b, &shape); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"log_level", "concurrency", "custom_hosts", "ip_maps"} {
		if _, ok := shape[key]; !ok {
			t.Fatalf("marshal 后缺少 %q：%s", key, b)
		}
	}
	if !bytes.Contains(b, []byte(`"unknown":1`)) {
		t.Fatalf("未识别的键在往返后丢失：%s", b)
	}
}

// TestClientConfigKeepsMalformedRaw 固定坏行语义：解析失败时原文保留，写回原样不丢。
func TestClientConfigKeepsMalformedRaw(t *testing.T) {
	var c ClientConfig
	if err := c.Scan([]byte(`{"log_level":`)); err != nil {
		t.Fatal(err)
	}
	if c.Raw() == "" {
		t.Fatal("非法 JSON 的原文没有保留")
	}
	if got := c.Encode(); got != `{"log_level":` {
		t.Fatalf("写回的不是原文：%q", got)
	}
}

func TestClientConfigColumnsPreserveConcurrentWrites(t *testing.T) {
	for name, open := range drivers(t) {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			ctx := context.Background()
			if err := st.SetClient(ctx, ClientBinding{Key: "edge", Type: ClientTypeLocal}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			wg.Add(2)
			go func() {
				defer wg.Done()
				for i := range 20 {
					if err := st.SetClientReportedConfig(ctx, "edge", fmt.Sprint(i)); err != nil {
						errs <- err
						return
					}
				}
			}()
			go func() {
				defer wg.Done()
				for i := range 20 {
					if err := st.SetClientServerConfig(ctx, "edge", ClientConfig{Concurrency: i}); err != nil {
						errs <- err
						return
					}
				}
			}()
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			got, ok, err := st.GetClient(ctx, "edge")
			if err != nil || !ok || got.Config != "19" || got.ServerConfig.Concurrency != 19 || got.Type != ClientTypeLocal {
				t.Fatalf("concurrent columns lost: %+v, %v", got, err)
			}
			if err := st.SetClientReportedConfig(ctx, "new-edge", "report"); err != nil {
				t.Fatal(err)
			}
			if err := st.SetClientServerConfig(ctx, "new-edge", ClientConfig{LogLevel: "debug"}); err != nil {
				t.Fatal(err)
			}
			got, ok, err = st.GetClient(ctx, "new-edge")
			if err != nil || !ok || got.Config != "report" || got.ServerConfig.LogLevel != "debug" || got.Type != ClientTypeProxy {
				t.Fatalf("new client columns lost: %+v, %v", got, err)
			}
		})
	}
}
