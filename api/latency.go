package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sublink/models"
	"sublink/node"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	defaultLatencyURL = "https://cp.cloudflare.com/generate_204"
	defaultGeoURL     = "http://ip-api.com/json/{ip}?fields=countryCode"
)

// LatencySettingsGet 获取延迟测试设置
func LatencySettingsGet(c *gin.Context) {
	cfg := models.ReadConfig()
	url := cfg.LatencyTestURL
	if url == "" {
		url = defaultLatencyURL
	}
	timeout := cfg.LatencyTimeoutMS
	if timeout <= 0 {
		timeout = 3000
	}
	geoURL := cfg.GeoQueryURL
	if geoURL == "" {
		geoURL = defaultGeoURL
	}
	dlURL := cfg.SpeedDownloadURL
	if dlURL == "" {
		dlURL = node.DefaultSpeedDownloadURL
	}
	ulURL := cfg.SpeedUploadURL
	if ulURL == "" {
		ulURL = node.DefaultSpeedUploadURL
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"data": gin.H{
			"url":         url,
			"timeout":     timeout,
			"geoUrl":      geoURL,
			"downloadUrl": dlURL,
			"uploadUrl":   ulURL,
		},
		"msg": "ok",
	})
}

// LatencySettingsSet 保存延迟测试设置
func LatencySettingsSet(c *gin.Context) {
	url := c.PostForm("url")
	timeout, err := strconv.Atoi(c.PostForm("timeout"))
	if err != nil || timeout <= 0 || timeout > 60000 {
		c.JSON(400, gin.H{"code": "00001", "msg": "超时时间不合法（1-60000 毫秒）"})
		return
	}
	geoURL := c.PostForm("geoUrl")
	dlURL := c.PostForm("downloadUrl")
	ulURL := c.PostForm("uploadUrl")
	models.SetConfig(models.Config{
		LatencyTestURL:   url,
		LatencyTimeoutMS: timeout,
		GeoQueryURL:      geoURL,
		SpeedDownloadURL: dlURL,
		SpeedUploadURL:   ulURL,
	})
	models.OpLogAdd("面板", "修改测速设置", url+" / "+strconv.Itoa(timeout)+"ms")
	c.JSON(200, gin.H{"code": "00000", "msg": "延迟设置已保存"})
}

// NodeLatencyTest 对全部节点做 TCP 握手延迟测试并保存结果
func NodeLatencyTest(c *gin.Context) {
	cfg := models.ReadConfig()
	timeoutMS := cfg.LatencyTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 3000
	}
	nodes, err := models.GetNodeList()
	if err != nil {
		c.JSON(500, gin.H{"code": "00001", "msg": "获取节点失败"})
		return
	}
	type result struct {
		ID      int `json:"id"`
		Latency int `json:"latency"` // -1 失败
	}
	results := make([]result, len(nodes))
	sem := make(chan struct{}, 10)
	var wg sync.WaitGroup
	d := time.Duration(timeoutMS) * time.Millisecond
	for i, n := range nodes {
		wg.Add(1)
		go func(idx int, nd models.Node) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			host, port, e := node.GetNodeAddr(nd.Link)
			if e != nil || host == "" {
				results[idx] = result{nd.ID, -1}
				return
			}
			start := time.Now()
			conn, e := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), d)
			if e != nil {
				results[idx] = result{nd.ID, -1}
				return
			}
			conn.Close()
			results[idx] = result{nd.ID, int(time.Since(start).Milliseconds())}
		}(i, n)
	}
	wg.Wait()
	_ = models.DB.Transaction(func(tx *gorm.DB) error {
		for i, n := range nodes {
			if err := tx.Model(&models.Node{}).Where("id = ?", n.ID).Update("latency", results[i].Latency).Error; err != nil {
				return err
			}
		}
		return nil
	})
	total := len(nodes)
	online := 0
	for _, r := range results {
		if r.Latency >= 0 {
			online++
		}
	}
	models.OpLogAdd("面板", "节点测速", fmt.Sprintf("%d/%d 可达", online, total))
	c.JSON(200, gin.H{"code": "00000", "data": results, "msg": "ok"})
}


// NodeGeoTest 查询全部节点服务器 IP 的归属国并保存
func NodeGeoTest(c *gin.Context) {
	cfg := models.ReadConfig()
	apiURL := cfg.GeoQueryURL
	if apiURL == "" {
		apiURL = defaultGeoURL
	}
	if !strings.Contains(apiURL, "{ip}") {
		c.JSON(400, gin.H{"code": "00001", "msg": "IP 查询地址需包含 {ip} 占位符"})
		return
	}
	nodes, err := models.GetNodeList()
	if err != nil {
		c.JSON(500, gin.H{"code": "00001", "msg": "获取节点失败"})
		return
	}
	type result struct {
		ID      int    `json:"id"`
		Country string `json:"country"`
	}
	results := make([]result, len(nodes))
	sem := make(chan struct{}, 3) // 限流，避免触发免费 API 限额
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 8 * time.Second}
	for i, n := range nodes {
		wg.Add(1)
		go func(idx int, nd models.Node) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			host, _, e := node.GetNodeAddr(nd.Link)
			if e != nil || host == "" {
				results[idx] = result{nd.ID, ""}
				return
			}
			ip := host
			if net.ParseIP(host) == nil {
				ips, e := net.LookupHost(host)
				if e != nil || len(ips) == 0 {
					results[idx] = result{nd.ID, ""}
					return
				}
				ip = ips[0]
			}
			resp, e := client.Get(strings.ReplaceAll(apiURL, "{ip}", ip))
			if e != nil {
				results[idx] = result{nd.ID, ""}
				return
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			country := ""
			var m map[string]interface{}
			if json.Unmarshal(body, &m) == nil {
				for _, k := range []string{"countryCode", "country_code", "country"} {
					if v, ok := m[k].(string); ok && v != "" {
						country = strings.ToUpper(strings.TrimSpace(v))
						if len(country) > 2 {
							country = country[:2]
						}
						break
					}
				}
			}
			results[idx] = result{nd.ID, country}
		}(i, n)
	}
	wg.Wait()
	found := 0
	_ = models.DB.Transaction(func(tx *gorm.DB) error {
		for i, n := range nodes {
			if err := tx.Model(&models.Node{}).Where("id = ?", n.ID).Update("country", results[i].Country).Error; err != nil {
				return err
			}
			if results[i].Country != "" {
				found++
			}
		}
		return nil
	})
	models.OpLogAdd("面板", "国家测试", fmt.Sprintf("%d/%d 已识别", found, len(nodes)))
	c.JSON(200, gin.H{"code": "00000", "data": results, "msg": "ok"})
}

// NodeSpeedTest 对单个节点执行真实代理测速（延迟 + 下载 + 上传）
func NodeSpeedTest(c *gin.Context) {
	idStr := c.PostForm("id")
	if idStr == "" {
		idStr = c.Query("id")
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		c.JSON(400, gin.H{"code": "00001", "msg": "节点 ID 不合法"})
		return
	}
	var nd models.Node
	if err := models.DB.Where("id = ?", id).First(&nd).Error; err != nil {
		c.JSON(404, gin.H{"code": "00001", "msg": "节点不存在"})
		return
	}
	cfg := models.ReadConfig()
	timeoutMS := cfg.LatencyTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 4000
	}
	res, err := node.RunNodeSpeedTest(c.Request.Context(), nd.Link, node.SpeedTestOptions{
		LatencyURL:     cfg.LatencyTestURL,
		LatencyTimeout: time.Duration(timeoutMS) * time.Millisecond,
		DownloadURL:    cfg.SpeedDownloadURL,
		UploadURL:      cfg.SpeedUploadURL,
		TransferLimit:  12 * time.Second,
	})
	if err != nil {
		c.JSON(400, gin.H{"code": "00001", "msg": err.Error()})
		return
	}
	models.DB.Model(&models.Node{}).Where("id = ?", nd.ID).Updates(map[string]interface{}{
		"latency":  res.Latency,
		"download": res.Download,
		"upload":   res.Upload,
	})
	if res.Latency < 0 {
		models.OpLogAdd("面板", "节点测速", fmt.Sprintf("%s 超时/不可达", nd.Name))
	} else {
		models.OpLogAdd("面板", "节点测速", fmt.Sprintf("%s %dms ↓%.2fMB/s ↑%.2fMB/s", nd.Name, res.Latency, res.Download, res.Upload))
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"data": gin.H{
			"id":       nd.ID,
			"latency":  res.Latency,
			"download": res.Download,
			"upload":   res.Upload,
		},
		"msg": "ok",
	})
}