package tpl

import (
	"os"
	"strings"
	"testing"
)

const testTplName = "e2e-unit-tpl.yaml"

var testTplBody = `# 单元测试模板注释（应被保留）
mixed-port: 7890

proxy-groups:
  - name: 测试组
    type: select
    proxies:
      - DIRECT
      - 自动选择
    hidden: true # 未识别字段，应被保留

rules:
  - DOMAIN,normal.example,DIRECT
  - MATCH,测试组
`

func TestParseSaveRoundTrip(t *testing.T) {
	path, err := SafeFilePath(testTplName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(testTplBody), 0666); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	// 1. 解析
	res, err := ParseFile(testTplName)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsYaml || len(res.Groups) != 1 || len(res.Rules) != 2 {
		t.Fatalf("解析结果异常: isYaml=%v groups=%d rules=%d", res.IsYaml, len(res.Groups), len(res.Rules))
	}
	if v, ok := res.Groups[0].Extra["hidden"].(bool); !ok || !v {
		t.Fatal("未识别字段 hidden 丢失")
	}

	// 2. 顶部插入规则后回写
	newRules := append([]string{"DOMAIN-SUFFIX,e2e-test.example,DIRECT"}, res.Rules...)
	if err := SaveStruct(testTplName, res.Groups, newRules, res.Providers, "测试"); err != nil {
		t.Fatal(err)
	}

	// 3. 验证：注释保留、新规则在最上面、MATCH 仍在末尾、extra 保留
	raw, _ := os.ReadFile(path)
	text := string(raw)
	if !strings.Contains(text, "# 单元测试模板注释（应被保留）") {
		t.Fatal("注释丢失")
	}
	if !strings.Contains(text, "hidden: true") {
		t.Fatal("未识别字段丢失")
	}
	if strings.Contains(text, `\U`) || strings.Contains(text, `\u`) || strings.Contains(text, `\x`) {
		t.Fatal("非 ASCII 字符被转义，应保持字面 UTF-8")
	}
	if !strings.Contains(text, "测试组") {
		t.Fatal("中文策略组名丢失")
	}
	res2, err := ParseFile(testTplName)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Rules[0] != "DOMAIN-SUFFIX,e2e-test.example,DIRECT" {
		t.Fatalf("新规则不在顶部: %v", res2.Rules)
	}
	if res2.Rules[len(res2.Rules)-1] != "MATCH,测试组" {
		t.Fatalf("MATCH 不在末尾: %v", res2.Rules)
	}

	// 4. 目标组不存在的规则应被拒绝
	bad := append([]string{"DOMAIN,bad.example,不存在的组"}, res2.Rules...)
	if err := SaveStruct(testTplName, res2.Groups, bad, res2.Providers, "测试"); err == nil {
		t.Fatal("无效目标规则未被拒绝")
	}

	// 5. 删除规则回写
	if err := SaveStruct(testTplName, res2.Groups, res2.Rules[1:], res2.Providers, "测试"); err != nil {
		t.Fatal(err)
	}
	res3, _ := ParseFile(testTplName)
	if len(res3.Rules) != 2 || res3.Rules[0] != "DOMAIN,normal.example,DIRECT" {
		t.Fatalf("删除后规则异常: %v", res3.Rules)
	}
}

func TestSplitRuleLogicalAndValidate(t *testing.T) {
	// 1. 逻辑规则 AND（带嵌套括号与逗号）
	rule := "AND,((PROCESS-NAME,harbor.exe),(DOMAIN,api.github.com)),REJECT"
	kind, body, target, extra, ok := SplitRule(rule)
	if !ok {
		t.Fatalf("expected logical rule to parse ok")
	}
	if kind != "AND" || body != "((PROCESS-NAME,harbor.exe),(DOMAIN,api.github.com))" || target != "REJECT" || extra != "" {
		t.Fatalf("unexpected split: kind=%q body=%q target=%q extra=%q", kind, body, target, extra)
	}

	// 2. 逻辑规则 NOT / OR
	k2, b2, t2, _, ok2 := SplitRule("NOT,((DOMAIN-SUFFIX,cn)),测试组")
	if !ok2 || k2 != "NOT" || b2 != "((DOMAIN-SUFFIX,cn))" || t2 != "测试组" {
		t.Fatalf("unexpected NOT split: ok=%v kind=%q body=%q target=%q", ok2, k2, b2, t2)
	}

	// 3. 带 no-resolve 的 IP-CIDR
	k3, b3, t3, e3, ok3 := SplitRule("IP-CIDR,10.0.0.0/8,DIRECT,no-resolve")
	if !ok3 || k3 != "IP-CIDR" || b3 != "10.0.0.0/8" || t3 != "DIRECT" || e3 != "no-resolve" {
		t.Fatalf("unexpected IP-CIDR split: ok=%v kind=%q body=%q target=%q extra=%q", ok3, k3, b3, t3, e3)
	}

	// 4. 括号不匹配应拒绝
	if _, _, _, _, ok := SplitRule("AND,((PROCESS-NAME,harbor.exe),(DOMAIN,api.github.com),REJECT"); ok {
		t.Fatalf("expected unbalanced parens to fail")
	}

	// 5. validateTpl 应通过合法逻辑规则，拒绝不存在的目标组
	s := &TplStruct{
		Groups: []TplGroup{{Name: "测试组", Type: "select"}},
		Rules:  []string{rule, "OR,((PROCESS-NAME,a.exe),(DOMAIN,b.com)),测试组", "MATCH,DIRECT"},
	}
	if issues := validateTpl(s); len(issues) != 0 {
		t.Fatalf("expected no validation issues, got %v", issues)
	}
	s.Rules = append(s.Rules, "AND,((PROCESS-NAME,a.exe)),不存在的组")
	if issues := validateTpl(s); len(issues) == 0 {
		t.Fatalf("expected validation issue for missing target group")
	}
}
