package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultSpeedDownloadURL = "https://speed.cloudflare.com/__down?bytes=10485760"
	DefaultSpeedUploadURL   = "https://speed.cloudflare.com/__up"
	defaultUploadBytes      = 5 * 1024 * 1024
)

// SpeedTestOptions 单节点测速参数
type SpeedTestOptions struct {
	LatencyURL     string
	LatencyTimeout time.Duration
	DownloadURL    string
	UploadURL      string
	TransferLimit  time.Duration
}

// SpeedTestResult 单节点测速结果（速度单位 MB/s；-1 表示失败）
type SpeedTestResult struct {
	Latency  int     `json:"latency"`
	Download float64 `json:"download"`
	Upload   float64 `json:"upload"`
}

// FindMihomoBinary 查找可用的 mihomo 内核可执行文件
func FindMihomoBinary() string {
	if p := os.Getenv("MIHOMO_PATH"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, candidate := range []string{"./mihomo", "./mihomo.exe", "/usr/local/bin/mihomo", "/app/mihomo"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if p, err := exec.LookPath("mihomo"); err == nil {
		return p
	}
	return ""
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func freeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// buildSpeedtestConfig 生成仅包含单个节点的最小 mihomo 配置
func buildSpeedtestConfig(port int, p Proxy) ([]byte, error) {
	if p.Name == "" {
		p.Name = "speedtest-node"
	}
	cfg := map[string]interface{}{
		"mixed-port": port,
		"allow-lan":  false,
		"mode":       "rule",
		"log-level":  "silent",
		"ipv6":       false,
		"proxies":    []Proxy{p},
		"rules":      []string{"MATCH," + p.Name},
	}
	return yaml.Marshal(cfg)
}

func waitPortReady(addr string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
		time.Sleep(80 * time.Millisecond)
	}
	return false
}

type zeroReader struct {
	remaining int64
}

func (z *zeroReader) Read(p []byte) (int, error) {
	if z.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > z.remaining {
		p = p[:z.remaining]
	}
	clear(p)
	z.remaining -= int64(len(p))
	return len(p), nil
}

// RunNodeSpeedTest 通过内置 mihomo 代理单节点，实测真实延迟、下载与上传速度
func RunNodeSpeedTest(ctx context.Context, link string, opts SpeedTestOptions) (SpeedTestResult, error) {
	bin := FindMihomoBinary()
	if bin == "" {
		return SpeedTestResult{}, errors.New("未找到 mihomo 内核可执行文件（需安装 mihomo 或使用官方 Docker 镜像）")
	}

	proxies := LinksToProxies([]string{link}, SqlConfig{Udp: true})
	if len(proxies) == 0 {
		return SpeedTestResult{}, errors.New("不支持或无法解析该节点协议链接")
	}
	p := proxies[0]

	port, err := freeLocalPort()
	if err != nil {
		return SpeedTestResult{}, fmt.Errorf("分配本地端口失败: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "sublink-speed-*")
	if err != nil {
		return SpeedTestResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	cfgBytes, err := buildSpeedtestConfig(port, p)
	if err != nil {
		return SpeedTestResult{}, err
	}
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(cfgPath, cfgBytes, 0600); err != nil {
		return SpeedTestResult{}, err
	}

	cmdCtx, cancelCmd := context.WithCancel(ctx)
	defer cancelCmd()
	cmd := exec.CommandContext(cmdCtx, bin, "-d", tmpDir, "-f", cfgPath)
	if err := cmd.Start(); err != nil {
		return SpeedTestResult{}, fmt.Errorf("启动 mihomo 失败: %w", err)
	}
	defer func() {
		cancelCmd()
		_ = cmd.Wait()
	}()

	proxyAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if !waitPortReady(proxyAddr, 4*time.Second) {
		return SpeedTestResult{}, errors.New("mihomo 代理端口启动超时")
	}

	proxyURL, _ := url.Parse("http://" + proxyAddr)
	transport := &http.Transport{
		Proxy:               http.ProxyURL(proxyURL),
		DisableKeepAlives:   false,
		TLSHandshakeTimeout: 6 * time.Second,
	}
	defer transport.CloseIdleConnections()

	if opts.LatencyURL == "" {
		opts.LatencyURL = "https://cp.cloudflare.com/generate_204"
	}
	if opts.LatencyTimeout <= 0 {
		opts.LatencyTimeout = 4 * time.Second
	}
	if opts.DownloadURL == "" {
		opts.DownloadURL = DefaultSpeedDownloadURL
	}
	if opts.UploadURL == "" {
		opts.UploadURL = DefaultSpeedUploadURL
	}
	if opts.TransferLimit <= 0 {
		opts.TransferLimit = 10 * time.Second
	}

	// 1. 真实代理延迟（HTTP 204）
	latClient := &http.Client{Transport: transport, Timeout: opts.LatencyTimeout}
	t0 := time.Now()
	resp, err := latClient.Get(opts.LatencyURL)
	if err != nil {
		return SpeedTestResult{Latency: -1, Download: -1, Upload: -1}, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return SpeedTestResult{Latency: -1, Download: -1, Upload: -1}, nil
	}
	res := SpeedTestResult{
		Latency: int(math.Max(1, float64(time.Since(t0).Milliseconds()))),
	}

	// 2. 下载测速
	dlClient := &http.Client{Transport: transport, Timeout: opts.TransferLimit}
	dlStart := time.Now()
	dlResp, err := dlClient.Get(opts.DownloadURL)
	if err != nil {
		res.Download = -1
	} else {
		n, _ := io.Copy(io.Discard, io.LimitReader(dlResp.Body, 64<<20))
		dlResp.Body.Close()
		elapsed := time.Since(dlStart).Seconds()
		if n > 0 && elapsed > 0 {
			res.Download = round2(float64(n) / elapsed / (1024 * 1024))
		} else {
			res.Download = -1
		}
	}

	// 3. 上传测速
	ulClient := &http.Client{Transport: transport, Timeout: opts.TransferLimit}
	ulStart := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opts.UploadURL, &zeroReader{remaining: defaultUploadBytes})
	if err != nil {
		res.Upload = -1
		return res, nil
	}
	req.ContentLength = defaultUploadBytes
	req.Header.Set("Content-Type", "application/octet-stream")
	ulResp, err := ulClient.Do(req)
	if err != nil {
		res.Upload = -1
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(ulResp.Body, 4096))
		ulResp.Body.Close()
		elapsed := time.Since(ulStart).Seconds()
		if ulResp.StatusCode < 400 && elapsed > 0 {
			res.Upload = round2(float64(defaultUploadBytes) / elapsed / (1024 * 1024))
		} else {
			res.Upload = -1
		}
	}

	return res, nil
}
