package node

import (
	"bytes"
	"context"
	"crypto/tls"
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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultSpeedDownloadURL = "https://speed.cloudflare.com/__down?bytes=52428800"
	DefaultSpeedUploadURL   = "https://speed.cloudflare.com/__up"
	defaultUploadChunkBytes = 16 * 1024 * 1024
	speedTestStreams        = 4
	speedWarmupDelay        = 1200 * time.Millisecond
	maxConcurrentSpeedTests = 3
)

// speedSem 限制同时运行的测速任务数量，避免大量 mihomo 进程耗尽资源
var speedSem = make(chan struct{}, maxConcurrentSpeedTests)

func acquireSpeedSlot(ctx context.Context) (func(), error) {
	select {
	case speedSem <- struct{}{}:
		return func() { <-speedSem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("测速任务繁忙，请稍后重试: %w", ctx.Err())
	}
}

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
	// 固定使用安全名称，避免节点名中的逗号/特殊字符破坏 MATCH 规则
	p.Name = "speedtest-node"
	cfg := map[string]interface{}{
		"mixed-port": port,
		"allow-lan":  false,
		"mode":       "rule",
		"log-level":  "warning",
		"ipv6":       false,
		"proxies":    []Proxy{p},
		"rules":      []string{"MATCH,speedtest-node"},
	}
	return yaml.Marshal(cfg)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.buf.String())
}

// exitState 记录 mihomo 进程退出状态；done 在 Wait 返回后关闭，
// 关闭后再读取 err 是安全的（channel 关闭提供 happens-before 保证）。
type exitState struct {
	done chan struct{}
	err  error
}

func waitPortReadyOrExit(addr string, timeout time.Duration, ctx context.Context, proc *exitState) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-proc.done:
			if proc.err != nil {
				return fmt.Errorf("mihomo 进程异常退出: %w", proc.err)
			}
			return errors.New("mihomo 进程提前退出")
		case <-ctx.Done():
			return fmt.Errorf("测速已取消: %w", ctx.Err())
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("测速已取消: %w", ctx.Err())
		case <-time.After(80 * time.Millisecond):
		}
	}
	return errors.New("mihomo 代理端口启动超时")
}

type countingZeroReader struct {
	remaining int64
	written   *atomic.Int64
}

func (z *countingZeroReader) Read(p []byte) (int, error) {
	if z.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > z.remaining {
		p = p[:z.remaining]
	}
	clear(p)
	z.remaining -= int64(len(p))
	if z.written != nil {
		z.written.Add(int64(len(p)))
	}
	return len(p), nil
}

type countingWriter struct {
	total *atomic.Int64
}

func (w countingWriter) Write(p []byte) (int, error) {
	n := len(p)
	w.total.Add(int64(n))
	return n, nil
}

// measureMultiStreamSpeed 在指定时间窗口内使用多条独立 TCP 连接并发测速，跳过首段慢启动/握手预热时间
func measureMultiStreamSpeed(parent context.Context, window time.Duration, streams int, worker func(ctx context.Context, counter *atomic.Int64) bool) float64 {
	if streams <= 0 {
		streams = 1
	}
	winCtx, cancel := context.WithTimeout(parent, window)
	defer cancel()

	var total atomic.Int64
	var okCount atomic.Int32
	var warmupBytes int64
	var warmupAt time.Time
	var warmupOnce sync.Once

	start := time.Now()
	doneTimer := make(chan struct{})
	go func() {
		defer close(doneTimer)
		t := time.NewTimer(speedWarmupDelay)
		defer t.Stop()
		select {
		case <-t.C:
			warmupOnce.Do(func() {
				warmupBytes = total.Load()
				warmupAt = time.Now()
			})
		case <-winCtx.Done():
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < streams; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if worker(winCtx, &total) {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	cancel()
	<-doneTimer

	if parent.Err() != nil {
		return -1
	}
	allBytes := total.Load()
	if allBytes <= 0 || (okCount.Load() == 0 && winCtx.Err() == nil) {
		return -1
	}
	if !warmupAt.IsZero() {
		steadyElapsed := time.Since(warmupAt).Seconds()
		steadyBytes := allBytes - warmupBytes
		if steadyElapsed >= 0.8 && steadyBytes > 0 {
			return round2(float64(steadyBytes) / steadyElapsed / (1024 * 1024))
		}
	}
	elapsed := time.Since(start).Seconds()
	if elapsed <= 0 || allBytes <= 0 {
		return -1
	}
	return round2(float64(allBytes) / elapsed / (1024 * 1024))
}

// RunNodeSpeedTest 通过内置 mihomo 代理单节点，实测真实延迟、下载与上传速度
func RunNodeSpeedTest(ctx context.Context, link string, opts SpeedTestOptions) (SpeedTestResult, error) {
	bin := FindMihomoBinary()
	if bin == "" {
		return SpeedTestResult{}, errors.New("未找到 mihomo 内核可执行文件（需安装 mihomo 或使用官方 Docker 镜像）")
	}
	if err := ctx.Err(); err != nil {
		return SpeedTestResult{}, fmt.Errorf("测速已取消: %w", err)
	}
	release, err := acquireSpeedSlot(ctx)
	if err != nil {
		return SpeedTestResult{}, err
	}
	defer release()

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
	var outBuf syncBuffer
	cmd := exec.CommandContext(cmdCtx, bin, "-d", tmpDir, "-f", cfgPath)
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Start(); err != nil {
		return SpeedTestResult{}, fmt.Errorf("启动 mihomo 失败: %w", err)
	}
	proc := &exitState{done: make(chan struct{})}
	go func() {
		proc.err = cmd.Wait()
		close(proc.done)
	}()
	defer func() {
		cancelCmd()
		<-proc.done
	}()

	proxyAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if err := waitPortReadyOrExit(proxyAddr, 6*time.Second, ctx, proc); err != nil {
		if msg := outBuf.String(); msg != "" {
			return SpeedTestResult{}, fmt.Errorf("%v (%s)", err, msg)
		}
		return SpeedTestResult{}, err
	}

	proxyURL, _ := url.Parse("http://" + proxyAddr)
	// 禁用 HTTP/2 多路复用，确保多协程并发真正建立多条独立 TCP 连接以跑满高 BDP 代理带宽
	newTransport := func() *http.Transport {
		return &http.Transport{
			Proxy:               http.ProxyURL(proxyURL),
			DisableKeepAlives:   false,
			ForceAttemptHTTP2:   false,
			TLSNextProto:        make(map[string]func(string, *tls.Conn) http.RoundTripper),
			TLSHandshakeTimeout: 6 * time.Second,
			MaxIdleConnsPerHost: speedTestStreams * 2,
		}
	}
	latTransport := newTransport()
	defer latTransport.CloseIdleConnections()
	latClient := &http.Client{Transport: latTransport}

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
		opts.TransferLimit = 8 * time.Second
	}

	failed := SpeedTestResult{Latency: -1, Download: -1, Upload: -1}

	// 1. 真实代理延迟（HTTP 204）
	latCtx, latCancel := context.WithTimeout(ctx, opts.LatencyTimeout)
	defer latCancel()
	latReq, err := http.NewRequestWithContext(latCtx, http.MethodGet, opts.LatencyURL, nil)
	if err != nil {
		return failed, nil
	}
	t0 := time.Now()
	resp, err := latClient.Do(latReq)
	if err != nil {
		if ctx.Err() != nil {
			return SpeedTestResult{}, fmt.Errorf("测速已取消: %w", ctx.Err())
		}
		return failed, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return failed, nil
	}
	res := SpeedTestResult{
		Latency: int(math.Max(1, float64(time.Since(t0).Milliseconds()))),
	}

	// 2. 多线程下载测速（4 条独立连接 + 跳过首段握手慢启动）
	dlTransport := newTransport()
	defer dlTransport.CloseIdleConnections()
	dlClient := &http.Client{Transport: dlTransport}
	res.Download = measureMultiStreamSpeed(ctx, opts.TransferLimit, speedTestStreams, func(wctx context.Context, counter *atomic.Int64) bool {
		anyOK := false
		for wctx.Err() == nil {
			req, err := http.NewRequestWithContext(wctx, http.MethodGet, opts.DownloadURL, nil)
			if err != nil {
				return anyOK
			}
			r, err := dlClient.Do(req)
			if err != nil {
				return anyOK
			}
			if r.StatusCode >= 400 {
				r.Body.Close()
				return anyOK
			}
			anyOK = true
			_, _ = io.Copy(countingWriter{total: counter}, io.LimitReader(r.Body, 128<<20))
			r.Body.Close()
		}
		return anyOK
	})
	if ctx.Err() != nil {
		return SpeedTestResult{}, fmt.Errorf("测速已取消: %w", ctx.Err())
	}

	// 3. 多线程上传测速（4 条独立连接 + 实时统计已发送字节）
	ulWindow := opts.TransferLimit
	if ulWindow > 7*time.Second {
		ulWindow = 7 * time.Second
	}
	ulTransport := newTransport()
	defer ulTransport.CloseIdleConnections()
	ulClient := &http.Client{Transport: ulTransport}
	res.Upload = measureMultiStreamSpeed(ctx, ulWindow, speedTestStreams, func(wctx context.Context, counter *atomic.Int64) bool {
		anyOK := false
		for wctx.Err() == nil {
			req, err := http.NewRequestWithContext(wctx, http.MethodPost, opts.UploadURL, &countingZeroReader{
				remaining: defaultUploadChunkBytes,
				written:   counter,
			})
			if err != nil {
				return anyOK
			}
			req.ContentLength = defaultUploadChunkBytes
			req.Header.Set("Content-Type", "application/octet-stream")
			r, err := ulClient.Do(req)
			if err != nil {
				return anyOK
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
			r.Body.Close()
			if r.StatusCode < 400 {
				anyOK = true
			} else {
				return anyOK
			}
		}
		return anyOK
	})
	if ctx.Err() != nil {
		return SpeedTestResult{}, fmt.Errorf("测速已取消: %w", ctx.Err())
	}

	return res, nil
}
