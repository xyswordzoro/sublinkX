package node

import (
	"context"
	"strings"
	"testing"
)

func TestBuildSpeedtestConfigAndMissingMihomo(t *testing.T) {
	proxies := LinksToProxies([]string{
		"trojan://pass123@1.2.3.4:443?sni=example.com#HK-Test",
	}, SqlConfig{Udp: true})
	if len(proxies) != 1 {
		t.Fatalf("expected 1 proxy, got %d", len(proxies))
	}

	cfgBytes, err := buildSpeedtestConfig(17890, proxies[0])
	if err != nil {
		t.Fatalf("buildSpeedtestConfig failed: %v", err)
	}
	cfg := string(cfgBytes)
	if !strings.Contains(cfg, "mixed-port: 17890") || !strings.Contains(cfg, "MATCH,speedtest-node") {
		t.Fatalf("unexpected speedtest config:\n%s", cfg)
	}

	// 若未设置有效 mihomo 二进制且环境变量指向不存在路径，应返回明确错误
	t.Setenv("MIHOMO_PATH", "Z:\\nonexistent\\mihomo-bin")
	if FindMihomoBinary() == "" {
		_, err := RunNodeSpeedTest(context.Background(), "trojan://pass123@1.2.3.4:443#HK-Test", SpeedTestOptions{})
		if err == nil {
			t.Fatal("expected error when mihomo binary is missing")
		}
	}
}
