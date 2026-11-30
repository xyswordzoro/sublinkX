package middlewares

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"sublink/models"

	"github.com/gin-gonic/gin"
	"golang.org/x/text/encoding/simplifiedchinese"
)

var ipHTTPClient = &http.Client{Timeout: 5 * time.Second}

func GetIp(c *gin.Context) {
	c.Next()

	subnameVal, exists := c.Get("subname")
	if !exists {
		return
	}
	subnameStr, ok := subnameVal.(string)
	if !ok || subnameStr == "" {
		return
	}
	ip := c.ClientIP()

	// 异步查询 IP 归属地并记录访问日志，避免第三方接口抖动阻塞订阅下发
	go recordSubAccess(subnameStr, ip)
}

func lookupIPAddr(ip string) string {
	resp, err := ipHTTPClient.Get(fmt.Sprintf("https://whois.pconline.com.cn/ipJson.jsp?ip=%s&json=true", ip))
	if err != nil {
		log.Println("获取IP信息失败:", err)
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return ""
	}
	utf8Body, err := simplifiedchinese.GBK.NewDecoder().Bytes(body)
	if err != nil {
		return ""
	}
	var ipinfo struct {
		Addr string `json:"addr"`
	}
	if err := json.Unmarshal(utf8Body, &ipinfo); err != nil {
		log.Println("解析IP信息失败:", err)
		return ""
	}
	return ipinfo.Addr
}

func recordSubAccess(subname, ip string) {
	var sub models.Subcription
	sub.Name = subname
	if err := sub.Find(); err != nil {
		log.Println("查找订阅失败:", err)
		return
	}

	addr := lookupIPAddr(ip)
	now := time.Now().Format("2006-01-02 15:04:05")

	var iplog models.SubLogs
	iplog.IP = ip
	if err := iplog.Find(sub.ID); err != nil {
		newIplog := models.SubLogs{
			IP:            ip,
			Addr:          addr,
			SubcriptionID: sub.ID,
			Date:          now,
			Count:         1,
		}
		if err := newIplog.Add(); err != nil {
			log.Println("添加IP日志记录失败:", err)
		}
		return
	}

	iplog.Count++
	iplog.Date = now
	if addr != "" && iplog.Addr == "" {
		iplog.Addr = addr
	}
	if err := iplog.Update(); err != nil {
		log.Println("更新IP日志记录失败:", err)
	}
}
