package telegram

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"sublink/tpl"
)

/* ---------------- 会话状态 ---------------- */

type ruleSession struct {
	Step       string   // add_body: 等待规则内容 / add_kind: 等待类型 / add_target: 等待目标 / confirm: 等待确认
	File       string   // 目标模板文件
	Body       string   // 规则内容
	Kind       string   // 规则类型
	Target     string   // 目标策略
	Extra      string   // 附加参数（如 no-resolve）
	Targets    []string // 目标选择列表（回调里用下标）
	MsgAsk     int64    // 「请发送规则」提示消息
	MsgKind    int64    // 「选择规则类型」消息
	MsgTarget  int64    // 「选择目标策略组」消息
	MsgConfirm int64    // 确认卡片消息
}

// ruleCleanup 删除会话中所有中间提示消息（键盘随消息一起消失）
func ruleCleanup(token string, chatID int64) {
	ruleMu.Lock()
	s := ruleSess
	var ids []int64
	if s != nil {
		ids = []int64{s.MsgAsk, s.MsgKind, s.MsgTarget, s.MsgConfirm, ruleMenuMsg, ruleViewMsg}
	}
	ruleMenuMsg, ruleViewMsg = 0, 0
	ruleMu.Unlock()
	for _, id := range ids {
		deleteMessage(token, chatID, id)
	}
}

var (
	ruleMu    sync.Mutex
	ruleSess  *ruleSession
	ruleKinds = []string{
		"DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD", "DOMAIN-REGEX",
		"IP-CIDR", "IP-CIDR6", "GEOIP", "GEOSITE", "RULE-SET", "PROCESS-NAME",
		"AND", "OR", "NOT",
	}
	builtinTargets = []string{"DIRECT", "REJECT"}
)

func ruleResetSession() {
	ruleMu.Lock()
	ruleSess = nil
	ruleMu.Unlock()
}

// ruleIntercept 会话进行中时拦截普通文本输入（返回 true 表示已处理）
func ruleIntercept(token string, chatID int64, text string) bool {
	ruleMu.Lock()
	s := ruleSess
	ruleMu.Unlock()
	if s == nil || s.Step != "add_body" || strings.HasPrefix(text, "/") {
		return false
	}
	ruleHandleBody(token, chatID, s, text)
	return true
}

/* ---------------- 命令入口 ---------------- */

// handleRule /rule [模板名] — 模板规则管理
func handleRule(token string, chatID int64, arg string) {
	ruleResetSession()
	ruleDelStaleMenu(token, chatID) // 清掉上一轮残留的菜单/列表
	if arg != "" {
		for _, t := range tpl.ListFiles() {
			if t.File == arg {
				renderRuleMenu(token, chatID, 0, arg)
				return
			}
		}
		sendMessage(token, chatID, "模板不存在："+arg, nil)
	}
	renderRuleFiles(token, chatID, 0)
}

func renderRuleFiles(token string, chatID int64, messageID int64) {
	files := tpl.ListFiles()
	if len(files) == 0 {
		sendOrEdit(token, chatID, messageID, "未找到任何模板文件，请先在面板创建。", nil)
		return
	}
	var rows [][]map[string]string
	var row []map[string]string
	for i, f := range files {
		row = append(row, kbButton("📄 "+f.File, "rtpl:"+f.File))
		if len(row) == 2 || i == len(files)-1 {
			rows = append(rows, row)
			row = nil
		}
	}
	text := fmt.Sprintf("🗂 选择要管理规则的模板（共 %d 个）：", len(files))
	if messageID > 0 {
		editMessage(token, chatID, messageID, text, inlineKeyboard(rows))
		return
	}
	ruleMu.Lock()
	ruleMenuMsg = sendMessage(token, chatID, text, inlineKeyboard(rows))
	ruleMu.Unlock()
}

func sendOrEdit(token string, chatID int64, messageID int64, text string, kb map[string]interface{}) {
	var keyboard interface{}
	if !isNilKeyboard(kb) {
		keyboard = kb
	}
	// 原消息不存在/无法编辑时退回发送新消息，避免结果静默丢失
	if messageID > 0 && editMessage(token, chatID, messageID, text, keyboard) {
		return
	}
	sendMessage(token, chatID, text, keyboard)
}

var (
	ruleMenuMsg int64 // 「选择模板 / 模板菜单」消息 ID
	ruleViewMsg int64 // 「查看规则」列表消息 ID
)

// ruleDelStaleMenu 删除残留的模板菜单 / 规则列表消息（开始新流程时调用）
func ruleDelStaleMenu(token string, chatID int64) {
	ruleMu.Lock()
	menu, view := ruleMenuMsg, ruleViewMsg
	ruleMenuMsg, ruleViewMsg = 0, 0
	ruleMu.Unlock()
	deleteMessage(token, chatID, menu)
	deleteMessage(token, chatID, view)
}

func renderRuleMenu(token string, chatID int64, messageID int64, file string) {
	res, err := tpl.ParseFile(file)
	if err != nil {
		sendOrEdit(token, chatID, messageID, "❌ "+err.Error(), nil)
		return
	}
	if !res.IsYaml {
		sendOrEdit(token, chatID, messageID, "该模板不是可解析的 mihomo YAML，请在面板用原始文本编辑。", nil)
		return
	}
	text := fmt.Sprintf("🧩 模板：%s\n策略组 %d 个 · 规则 %d 条 · 规则集 %d 个",
		file, len(res.Groups), len(res.Rules), len(res.Providers))
	kb := inlineKeyboard([][]map[string]string{
		{kbButton("➕ 添加规则", "radd:"+file), kbButton("📋 查看规则", "rview:"+file)},
		{kbButton("🔙 重新选择模板", "rfiles")},
	})
	if messageID > 0 {
		// 编辑原「选择模板」消息，ID 不变
		editMessage(token, chatID, messageID, text, kb)
		return
	}
	ruleMu.Lock()
	ruleMenuMsg = sendMessage(token, chatID, text, kb)
	ruleMu.Unlock()
}

/* ---------------- 添加规则 ---------------- */

func ruleAskBody(token string, chatID int64, messageID int64, file string) {
	ruleDelStaleMenu(token, chatID) // 进入添加流程，清掉模板菜单与旧列表
	ruleMu.Lock()
	ruleSess = &ruleSession{Step: "add_body", File: file}
	ruleMu.Unlock()
	kb := inlineKeyboard([][]map[string]string{{kbButton("❌ 取消", "rcancel")}})
	msgID := sendMessage(token, chatID,
		"➕ 向模板「"+file+"」添加规则\n\n请发送规则，两种写法：\n"+
			"① 完整格式：DOMAIN,ads.example.com,REJECT\n"+
			"   逻辑规则：AND,((PROCESS-NAME,harbor.exe),(DOMAIN,api.github.com)),REJECT\n"+
			"② 简写：只发内容，如 ads.example.com\n\n"+
			"新规则将插入到列表最上面（MATCH 兜底规则自动追加到末尾）。", kb)
	ruleMu.Lock()
	if ruleSess != nil {
		ruleSess.MsgAsk = msgID
	}
	ruleMu.Unlock()
}

// ruleHandleBody 处理用户发送的规则内容
func ruleHandleBody(token string, chatID int64, s *ruleSession, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	deleteMessage(token, chatID, s.MsgAsk) // 清掉「请发送规则」提示
	// 若以 "(" 开头且以 ")" 结尾，说明是逻辑规则条件体简写（内含逗号），直接走类型选择
	isLogicalBodyShorthand := strings.HasPrefix(text, "(") && strings.HasSuffix(text, ")")
	if strings.Contains(text, ",") && !isLogicalBodyShorthand {
		kind, body, target, extra, ok := tpl.SplitRule(text)
		validKind := kind == "MATCH"
		for _, k := range ruleKinds {
			if k == kind {
				validKind = true
				break
			}
		}
		if !ok || !validKind {
			sendMessage(token, chatID,
				"❌ 格式不正确。完整格式示例：\nDOMAIN,ads.example.com,REJECT\nAND,((PROCESS-NAME,harbor.exe),(DOMAIN,api.github.com)),REJECT\n\n或只发内容简写，如：ads.example.com", nil)
			return
		}
		s.Kind = kind
		s.Body = body
		s.Target = target
		s.Extra = extra
		ruleConfirm(token, chatID, s)
		return
	}
	// 简写：只有内容，进入类型选择
	ruleMu.Lock()
	s.Body = text
	s.Step = "add_kind"
	ruleMu.Unlock()
	var rows [][]map[string]string
	var row []map[string]string
	for i, k := range ruleKinds {
		row = append(row, kbButton(k, "rk:"+strconv.Itoa(i)))
		if len(row) == 2 || i == len(ruleKinds)-1 {
			rows = append(rows, row)
			row = nil
		}
	}
	rows = append(rows, []map[string]string{kbButton("❌ 取消", "rcancel")})
	msgID := sendMessage(token, chatID, "选择规则类型：", inlineKeyboard(rows))
	ruleMu.Lock()
	s.MsgKind = msgID
	ruleMu.Unlock()
}

// ruleAskTarget 类型已定，展示目标策略选择
func ruleAskTarget(token string, chatID int64, s *ruleSession) {
	deleteMessage(token, chatID, s.MsgKind) // 清掉「选择规则类型」
	res, err := tpl.ParseFile(s.File)
	if err != nil {
		sendMessage(token, chatID, "❌ "+err.Error(), nil)
		return
	}
	targets := append([]string{}, builtinTargets...)
	for _, g := range res.Groups {
		if g.Name != "" {
			targets = append(targets, g.Name)
		}
	}
	ruleMu.Lock()
	s.Targets = targets
	s.Step = "add_target"
	ruleMu.Unlock()
	var rows [][]map[string]string
	var row []map[string]string
	for i, t := range targets {
		row = append(row, kbButton(t, "rt:"+strconv.Itoa(i)))
		if len(row) == 2 || i == len(targets)-1 {
			rows = append(rows, row)
			row = nil
		}
	}
	rows = append(rows, []map[string]string{kbButton("❌ 取消", "rcancel")})
	msgID := sendMessage(token, chatID,
		fmt.Sprintf("规则类型 %s，内容 %s\n选择目标策略组：", s.Kind, s.Body), inlineKeyboard(rows))
	ruleMu.Lock()
	s.MsgTarget = msgID
	ruleMu.Unlock()
}

// ruleConfirm 显示确认卡片
func ruleConfirm(token string, chatID int64, s *ruleSession) {
	deleteMessage(token, chatID, s.MsgTarget) // 清掉「选择目标策略组」
	if s.Kind == "MATCH" {
		deleteMessage(token, chatID, s.MsgKind) // 完整格式跳过了目标选择，清掉类型选择残留
	}
	ruleMu.Lock()
	s.Step = "confirm"
	ruleMu.Unlock()
	var rule string
	if s.Kind == "MATCH" {
		rule = "MATCH," + s.Target
	} else {
		rule = s.Kind + "," + s.Body + "," + s.Target
		if s.Extra != "" {
			rule += "," + s.Extra
		}
	}
	pos := "插入到规则最上面"
	if s.Kind == "MATCH" {
		pos = "追加到规则末尾（兜底规则）"
	}
	kb := inlineKeyboard([][]map[string]string{
		{kbButton("✅ 确认添加", "rgo"), kbButton("❌ 取消", "rcancel")},
	})
	msgID := sendMessage(token, chatID,
		"📝 确认规则：\n<code>"+htmlEscape(rule)+"</code>\n\n"+pos+"\n目标模板："+s.File, kb)
	ruleMu.Lock()
	s.MsgConfirm = msgID
	ruleMu.Unlock()
}

// ruleSave 确认写入模板
func ruleSave(token string, chatID int64) {
	ruleMu.Lock()
	s := ruleSess
	ruleMu.Unlock()
	if s == nil || s.Step != "confirm" {
		sendMessage(token, chatID, "会话已失效，请重新发送 /rule。", nil)
		return
	}
	res, err := tpl.ParseFile(s.File)
	if err != nil {
		sendMessage(token, chatID, "❌ "+err.Error(), nil)
		return
	}
	var rule string
	if s.Kind == "MATCH" {
		rule = "MATCH," + s.Target
		res.Rules = append(res.Rules, rule)
	} else {
		rule = s.Kind + "," + s.Body + "," + s.Target
		if s.Extra != "" {
			rule += "," + s.Extra
		}
		res.Rules = append([]string{rule}, res.Rules...)
	}
	if err := tpl.SaveStruct(s.File, res.Groups, res.Rules, res.Providers, "Telegram"); err != nil {
		sendMessage(token, chatID, "❌ 保存失败："+err.Error(), nil)
		return
	}
	file := s.File
	total := len(res.Rules)
	ruleCleanup(token, chatID) // 清掉确认卡片等中间消息
	ruleResetSession()
	sendMessage(token, chatID,
		fmt.Sprintf("✅ 已添加规则\n<code>%s</code>\n\n模板「%s」现有 %d 条规则，订阅将即时生效。",
			htmlEscape(rule), file, total), nil)
}

/* ---------------- 查看 / 删除规则 ---------------- */

const ruleViewCount = 10

func renderRuleView(token string, chatID int64, messageID int64, file string) {
	res, err := tpl.ParseFile(file)
	if err != nil {
		sendOrEdit(token, chatID, messageID, "❌ "+err.Error(), nil)
		return
	}
	if len(res.Rules) == 0 {
		sendOrEdit(token, chatID, messageID, "模板「"+file+"」暂无规则。", nil)
		return
	}
	var sb strings.Builder
	var rows [][]map[string]string
	var row []map[string]string
	n := len(res.Rules)
	if n > ruleViewCount {
		n = ruleViewCount
	}
	for i := 0; i < n; i++ {
		r := res.Rules[i]
		sb.WriteString(fmt.Sprintf("%d. <code>%s</code>\n", i+1, htmlEscape(short(r))))
		if isMatchRule(r) {
			sb.WriteString("　（兜底规则，不可删除）\n")
			continue
		}
		row = append(row, kbButton("🗑 "+strconv.Itoa(i+1), "rdel:"+strconv.Itoa(i)+":"+file))
		if len(row) == 4 || i == n-1 {
			rows = append(rows, row)
			row = nil
		}
	}
	rows = append(rows, []map[string]string{kbButton("🔙 返回", "rtpl:"+file)})
	note := ""
	if len(res.Rules) > ruleViewCount {
		note = fmt.Sprintf("\n\n仅显示前 %d 条（共 %d 条），更多请在面板查看。", ruleViewCount, len(res.Rules))
	}
	text := fmt.Sprintf("📋 模板「%s」规则：\n\n%s%s", file, sb.String(), note)
	if messageID > 0 {
		// 回调路径：删除旧列表并发新消息（按钮变化，编辑同一消息易与其他流程冲突）
		ruleMu.Lock()
		old := ruleViewMsg
		if old != messageID {
			deleteMessage(token, chatID, old)
		}
		ruleViewMsg = sendMessage(token, chatID, text, inlineKeyboard(rows))
		ruleMu.Unlock()
		return
	}
	ruleMu.Lock()
	deleteMessage(token, chatID, ruleViewMsg)
	ruleViewMsg = sendMessage(token, chatID, text, inlineKeyboard(rows))
	ruleMu.Unlock()
}

func isMatchRule(rule string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(rule)), "MATCH")
}

// ruleDelete 删除指定下标的规则并回写
func ruleDelete(token string, chatID int64, messageID int64, cbID, file string, idx int) {
	res, err := tpl.ParseFile(file)
	if err != nil {
		answerCallback(token, cbID, "模板读取失败")
		return
	}
	if idx < 0 || idx >= len(res.Rules) {
		answerCallback(token, cbID, "规则不存在")
		return
	}
	if isMatchRule(res.Rules[idx]) {
		answerCallback(token, cbID, "MATCH 兜底规则不可删除")
		return
	}
	res.Rules = append(res.Rules[:idx], res.Rules[idx+1:]...)
	if err := tpl.SaveStruct(file, res.Groups, res.Rules, res.Providers, "Telegram"); err != nil {
		answerCallback(token, cbID, "保存失败")
		sendMessage(token, chatID, "❌ 删除失败："+err.Error(), nil)
		return
	}
	answerCallback(token, cbID, "已删除")
	renderRuleView(token, chatID, messageID, file)
}

/* ---------------- 回调分发 ---------------- */

// ruleCallback 处理 rule:* 回调；返回 true 表示已处理
func ruleCallback(token string, chatID int64, messageID int64, cbID, data string) bool {
	switch {
	case data == "rfiles":
		ruleResetSession()
		renderRuleFiles(token, chatID, messageID)
		answerCallback(token, cbID, "")
	case strings.HasPrefix(data, "rtpl:"):
		ruleResetSession()
		file := strings.TrimPrefix(data, "rtpl:")
		// 从「查看规则」返回：删除列表消息，重发新菜单；否则原地编辑菜单
		ruleMu.Lock()
		isView := messageID == ruleViewMsg
		if isView {
			ruleViewMsg = 0
		}
		ruleMu.Unlock()
		if isView {
			deleteMessage(token, chatID, messageID)
			renderRuleMenu(token, chatID, 0, file)
		} else {
			renderRuleMenu(token, chatID, messageID, file)
		}
		answerCallback(token, cbID, "")
	case strings.HasPrefix(data, "radd:"):
		ruleAskBody(token, chatID, messageID, strings.TrimPrefix(data, "radd:"))
		answerCallback(token, cbID, "")
	case strings.HasPrefix(data, "rview:"):
		// 菜单消息被规则列表取代，避免两者同时驻留
		ruleMu.Lock()
		if ruleMenuMsg == messageID {
			ruleMenuMsg = 0
		}
		ruleMu.Unlock()
		deleteMessage(token, chatID, messageID)
		renderRuleView(token, chatID, 0, strings.TrimPrefix(data, "rview:"))
		answerCallback(token, cbID, "")
	case strings.HasPrefix(data, "rdel:"):
		payload := strings.TrimPrefix(data, "rdel:")
		i := strings.Index(payload, ":")
		if i < 0 {
			answerCallback(token, cbID, "参数错误")
			return true
		}
		idx, _ := strconv.Atoi(payload[:i])
		// 旧列表的按钮序号已失效，删除宿主消息后重发新列表
		deleteMessage(token, chatID, messageID)
		ruleMu.Lock()
		if ruleViewMsg == messageID {
			ruleViewMsg = 0
		}
		ruleMu.Unlock()
		ruleDelete(token, chatID, messageID, cbID, payload[i+1:], idx)
	case data == "rcancel":
		ruleCleanup(token, chatID) // 清掉所有中间提示消息
		ruleResetSession()
		sendMessage(token, chatID, "已取消。发送 /rule 重新开始。", nil)
		answerCallback(token, cbID, "已取消")
	case strings.HasPrefix(data, "rk:"):
		ruleMu.Lock()
		s := ruleSess
		i, _ := strconv.Atoi(strings.TrimPrefix(data, "rk:"))
		if s == nil || s.Step != "add_kind" || i < 0 || i >= len(ruleKinds) {
			ruleMu.Unlock()
			answerCallback(token, cbID, "会话已失效，请重新发送 /rule")
			return true
		}
		s.Kind = ruleKinds[i]
		kind := s.Kind
		ruleMu.Unlock()
		if kind == "RULE-SET" {
			res, err := tpl.ParseFile(s.File)
			if err != nil || !hasProvider(res, s.Body) {
				sendMessage(token, chatID,
					"❌ 模板中不存在规则集「"+s.Body+"」。\n请先在面板模板编辑器里添加规则集（rule-providers），再用 RULE-SET 引用。", nil)
				answerCallback(token, cbID, "缺少规则集")
				return true
			}
		}
		ruleAskTarget(token, chatID, s)
		answerCallback(token, cbID, "")
	case strings.HasPrefix(data, "rt:"):
		ruleMu.Lock()
		s := ruleSess
		i, _ := strconv.Atoi(strings.TrimPrefix(data, "rt:"))
		if s == nil || s.Step != "add_target" || i < 0 || i >= len(s.Targets) {
			ruleMu.Unlock()
			answerCallback(token, cbID, "会话已失效，请重新发送 /rule")
			return true
		}
		s.Target = s.Targets[i]
		ruleMu.Unlock()
		ruleConfirm(token, chatID, s)
		answerCallback(token, cbID, "")
	case data == "rgo":
		ruleSave(token, chatID)
		answerCallback(token, cbID, "")
	}
	return true
}

func hasProvider(res tpl.TplStruct, name string) bool {
	for _, p := range res.Providers {
		if p.Name == name {
			return true
		}
	}
	return false
}
