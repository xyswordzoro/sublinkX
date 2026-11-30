package api

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sublink/models"
	"sublink/node"

	"github.com/gin-gonic/gin"
)

var subHTTPClient = &http.Client{Timeout: 15 * time.Second}

// Md5 计算字符串的十六进制 MD5
func Md5(src string) string {
	m := md5.New()
	m.Write([]byte(src))
	return hex.EncodeToString(m.Sum(nil))
}

// subNodeList 订阅自动包含全部节点（下发时动态读取，节点增删立即生效）
func subNodeList() []models.Node {
	ns, err := models.GetNodeList()
	if err != nil {
		return nil
	}
	return ns
}

// fetchRemoteSubLinks 带超时拉取远程订阅链接并解码为节点行
func fetchRemoteSubLinks(rawURL string) []string {
	resp, err := subHTTPClient.Get(rawURL)
	if err != nil {
		log.Println("拉取远程订阅失败:", rawURL, err)
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		log.Println("读取远程订阅失败:", rawURL, err)
		return nil
	}
	decoded := node.Base64Decode(string(body))
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(decoded, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// expandSubNodeLinks 将节点列表展开为单条分享链接切片（支持逗号分隔与远程订阅 URL）
func expandSubNodeLinks(nodes []models.Node) []string {
	var urls []string
	for _, v := range nodes {
		link := strings.TrimSpace(v.Link)
		if link == "" {
			continue
		}
		switch {
		case strings.Contains(link, ","):
			for _, part := range strings.Split(link, ",") {
				if p := strings.TrimSpace(part); p != "" {
					urls = append(urls, p)
				}
			}
		case strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://"):
			urls = append(urls, fetchRemoteSubLinks(link)...)
		default:
			urls = append(urls, link)
		}
	}
	return urls
}

// GetClient 统一订阅下发入口（无全局可变状态，并发安全）
func GetClient(c *gin.Context) {
	token := strings.TrimSpace(c.Query("token"))
	clientParam := strings.ToLower(strings.TrimSpace(c.Query("client")))
	if token == "" {
		log.Println("token为空")
		c.String(http.StatusBadRequest, "token为空")
		return
	}
	var subModel models.Subcription
	list, err := subModel.List()
	if err != nil {
		c.String(http.StatusInternalServerError, "读取订阅列表失败")
		return
	}
	targetToken := strings.ToLower(token)
	var matched *models.Subcription
	for i := range list {
		if Md5(list[i].Name) == targetToken {
			matched = &list[i]
			break
		}
	}
	if matched == nil {
		c.String(http.StatusNotFound, "找不到对应订阅")
		return
	}

	switch clientParam {
	case "clash":
		renderClash(c, *matched)
		return
	case "surge":
		renderSurge(c, *matched)
		return
	case "v2ray":
		renderV2ray(c, *matched)
		return
	}

	ua := strings.ToLower(c.Request.UserAgent())
	switch {
	case strings.Contains(ua, "clash"):
		renderClash(c, *matched)
	case strings.Contains(ua, "surge"):
		renderSurge(c, *matched)
	default:
		renderV2ray(c, *matched)
	}
}

func renderV2ray(c *gin.Context, sub models.Subcription) {
	urls := expandSubNodeLinks(subNodeList())
	baselist := ""
	if len(urls) > 0 {
		baselist = strings.Join(urls, "\n") + "\n"
	}
	c.Set("subname", sub.Name)
	filename := fmt.Sprintf("%s.txt", sub.Name)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = c.Writer.WriteString(node.Base64Encode(baselist))
}

func renderClash(c *gin.Context, sub models.Subcription) {
	urls := expandSubNodeLinks(subNodeList())
	var configs node.SqlConfig
	if err := json.Unmarshal([]byte(sub.Config), &configs); err != nil {
		c.String(http.StatusInternalServerError, "配置读取错误")
		return
	}
	decodedClash, err := node.EncodeClash(urls, configs)
	if err != nil {
		c.String(http.StatusInternalServerError, err.Error())
		return
	}
	c.Set("subname", sub.Name)
	filename := fmt.Sprintf("%s.yaml", sub.Name)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = c.Writer.Write(decodedClash)
}

func renderSurge(c *gin.Context, sub models.Subcription) {
	urls := expandSubNodeLinks(subNodeList())
	var configs node.SqlConfig
	if err := json.Unmarshal([]byte(sub.Config), &configs); err != nil {
		c.String(http.StatusInternalServerError, "配置读取错误")
		return
	}
	decodedSurge, err := node.EncodeSurge(urls, configs)
	if err != nil {
		c.String(http.StatusInternalServerError, err.Error())
		return
	}
	c.Set("subname", sub.Name)
	filename := fmt.Sprintf("%s.conf", sub.Name)
	encodedFilename := url.QueryEscape(filename)
	c.Writer.Header().Set("Content-Disposition", "inline; filename*=utf-8''"+encodedFilename)
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if strings.Contains(decodedSurge, "#!MANAGED-CONFIG") {
		_, _ = c.Writer.WriteString(decodedSurge)
		return
	}
	host := c.Request.Host
	reqURL := c.Request.URL.String()
	interval := fmt.Sprintf("#!MANAGED-CONFIG %s interval=86400 strict=false", host+reqURL)
	_, _ = c.Writer.WriteString(interval + "\n" + decodedSurge)
}
