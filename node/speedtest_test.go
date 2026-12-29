package node

import (
	"context"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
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

func TestBuildSpeedtestConfigSanitizesProxyName(t *testing.T) {
	p := Proxy{
		Name:     "evil,MATCH,DIRECT\nname: injected",
		Type:     "trojan",
		Server:   "1.2.3.4",
		Port:     443,
		Password: "pw",
	}
	cfgBytes, err := buildSpeedtestConfig(18080, p)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Proxies []Proxy  `yaml:"proxies"`
		Rules   []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(cfgBytes, &parsed); err != nil {
		t.Fatalf("config should be valid yaml: %v", err)
	}
	if len(parsed.Proxies) != 1 || parsed.Proxies[0].Name != "speedtest-node" {
		t.Fatalf("proxy name not sanitized: %+v", parsed.Proxies)
	}
	if len(parsed.Rules) != 1 || parsed.Rules[0] != "MATCH,speedtest-node" {
		t.Fatalf("rules unexpected: %+v", parsed.Rules)
	}
	if strings.Contains(string(cfgBytes), "evil") {
		t.Fatalf("original proxy name leaked into config:\n%s", cfgBytes)
	}
}

func TestWaitPortReadyOrExitProcessExit(t *testing.T) {
	proc := &exitState{done: make(chan struct{}), err: context.DeadlineExceeded}
	close(proc.done)
	start := time.Now()
	err := waitPortReadyOrExit("127.0.0.1:1", 5*time.Second, context.Background(), proc)
	if err == nil {
		t.Fatal("进程已退出时应返回错误")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("应在检测到退出后立即返回，耗时 %v", time.Since(start))
	}
}

func TestAcquireSpeedSlotRespectsContext(t *testing.T) {
	// 占满全部槽位，验证等待中的调用可通过上下文取消退出
	for i := 0; i < maxConcurrentSpeedTests; i++ {
		speedSem <- struct{}{}
	}
	defer func() {
		for i := 0; i < maxConcurrentSpeedTests; i++ {
			<-speedSem
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := acquireSpeedSlot(ctx); err == nil {
		t.Fatal("槽位已满且上下文超时时应返回错误")
	}
}
