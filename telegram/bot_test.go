package telegram

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"sublink/models"
)

func TestNormalizeServerHost(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", "http://127.0.0.1:8000"},
		{"example.com:8000", "http://example.com:8000"},
		{"https://sub.example.com:2022", "https://sub.example.com:2022"},
		{"http://example.com", "http://example.com"},
		{"https://example.com/", "https://example.com"},
		{"  https://example.com/  ", "https://example.com"},
	}
	for _, c := range cases {
		if got := normalizeServerHost(c.in); got != c.want {
			t.Errorf("normalizeServerHost(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	cases := []struct {
		text, cmd, arg string
	}{
		{"/speed", "speed", ""},
		{"/speed HK-01", "speed", "HK-01"},
		{"/speed@MyBot HK 01", "speed", "HK 01"},
		{"/ADD@bot anytls://x", "add", "anytls://x"},
		{"/rule e2e.yaml", "rule", "e2e.yaml"},
		{"/speedy", "speedy", ""}, // 不应被当成 /speed
		{"anytls://host:443#n", "", ""},
		{"plain text", "", ""},
		{"/help", "help", ""},
	}
	for _, c := range cases {
		cmd, arg := splitCommand(c.text)
		if cmd != c.cmd || arg != c.arg {
			t.Errorf("splitCommand(%q) = (%q,%q), want (%q,%q)", c.text, cmd, arg, c.cmd, c.arg)
		}
	}
}

func TestStoredResultFormatting(t *testing.T) {
	if got := fmtStoredLatency(0); got != "未测速" {
		t.Errorf("latency 0 => %q", got)
	}
	if got := fmtStoredLatency(-1); got != "超时" {
		t.Errorf("latency -1 => %q", got)
	}
	if got := fmtStoredLatency(123); got != "123 ms" {
		t.Errorf("latency 123 => %q", got)
	}
	if got := fmtStoredSpeed(0); got != "未测速" {
		t.Errorf("speed 0 => %q", got)
	}
	if got := fmtStoredSpeed(-1); got != "失败" {
		t.Errorf("speed -1 => %q", got)
	}
	if got := fmtStoredSpeed(2.5); got != "2.50 MB/s" {
		t.Errorf("speed 2.5 => %q", got)
	}
}

func TestKeyboardTruncation(t *testing.T) {
	nodes := make([]models.Node, maxKeyboardNodes+5)
	for i := range nodes {
		nodes[i] = models.Node{ID: i + 1, Name: strings.Repeat("节点", 20)}
	}
	rows := buildNodeRows(nodes, "sp:", "⚡ ")
	count := 0
	for _, row := range rows {
		for _, btn := range row {
			count++
			if len([]rune(btn["text"])) > maxButtonRunes+2 { // 前缀 + 截断省略号
				t.Errorf("按钮文本过长: %q", btn["text"])
			}
		}
	}
	if count != maxKeyboardNodes {
		t.Fatalf("应截断为 %d 个按钮，实际 %d", maxKeyboardNodes, count)
	}
}

func TestClipMessage(t *testing.T) {
	if got := clipMessage("short"); got != "short" {
		t.Errorf("短文本不应被改写: %q", got)
	}
	long := strings.Repeat("a", maxMessageRunes+100)
	got := clipMessage(long)
	if !strings.HasSuffix(got, "已截断）") {
		t.Errorf("长文本应追加截断提示")
	}
	// 不截断 HTML 实体中间
	withEntity := strings.Repeat("a", maxMessageRunes-2) + "&amp;tail"
	got = clipMessage(withEntity)
	if strings.Contains(got, "&a") || strings.HasSuffix(strings.Split(got, "\n\n")[0], "&") {
		t.Errorf("不应在 HTML 实体中间截断: %q", got[len(got)-30:])
	}
}

type captureTGRoundTripper struct {
	bodies [][]byte
}

func (c *captureTGRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	c.bodies = append(c.bodies, b)
	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Request:    r,
	}, nil
}

func TestNilKeyboardOmittedFromReplyMarkup(t *testing.T) {
	rt := &captureTGRoundTripper{}
	old := httpClient
	httpClient = &http.Client{Transport: rt}
	defer func() { httpClient = old }()

	var typedNil map[string]interface{}
	sendMessage("fake-token", 1, "msg", typedNil)
	editMessage("fake-token", 1, 2, "msg", nil)
	sendOrEdit("fake-token", 1, 2, "msg", typedNil)

	if len(rt.bodies) != 3 {
		t.Fatalf("应发出 3 个请求，实际 %d", len(rt.bodies))
	}
	for i, b := range rt.bodies {
		var payload map[string]interface{}
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Fatalf("请求 %d JSON 解析失败: %v", i, err)
		}
		if _, exists := payload["reply_markup"]; exists {
			t.Fatalf("请求 %d 不应包含 reply_markup: %s", i, string(b))
		}
	}

	// 非空键盘仍应正常携带
	kb := inlineKeyboard([][]map[string]string{{kbButton("A", "a")}})
	rt.bodies = nil
	sendMessage("fake-token", 1, "msg", kb)
	var payload map[string]interface{}
	if err := json.Unmarshal(rt.bodies[0], &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["reply_markup"].(map[string]interface{}); !ok {
		t.Fatalf("非空键盘应写入 reply_markup: %s", string(rt.bodies[0]))
	}
}

func TestPrepareLinkSpeed(t *testing.T) {
	link := "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206TDdkZTYwWkZvWktpbDN4TkJ5OWp6UT09@sh-jp.111777.xyz:59283#SH-JP"
	name, err := prepareLinkSpeed(link)
	if err != nil {
		t.Fatalf("合法 ss 链接解析失败: %v", err)
	}
	if name != "SH-JP" {
		t.Fatalf("节点名解析错误: got %q want SH-JP", name)
	}
	bad := []string{"", "not-a-link", "unknown://foo@bar:1#x"}
	for _, b := range bad {
		if _, err := prepareLinkSpeed(b); err == nil {
			t.Errorf("非法链接应返回错误: %q", b)
		}
	}
}

func TestDelCallbackSingleQuery(t *testing.T) {
	defer setupTestDB(t)()

	link := "anytls://secret@3.3.3.3:8443?sni=c.com#DEL-TEST"
	handleUpdate("fake-token", msgUpdate(991001, link))
	nodes, err := models.GetNodeList()
	if err != nil || len(nodes) != 1 {
		t.Fatalf("准备节点失败: %v %+v", err, nodes)
	}
	id := int(nodes[0].ID)
	handleCallback("fake-token", 12345, 100, "cb-del", "del:"+strconv.Itoa(id))
	after, _ := models.GetNodeList()
	if len(after) != 0 {
		t.Fatalf("删除回调后仍有节点: %+v", after)
	}
}
