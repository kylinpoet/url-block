package rules

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreSeparateListsAndLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "rules.json")

	// 旧版单名单（黑名单模式）→ 迁移到 blacklist，whitelist 为空
	if err := os.WriteFile(file, []byte(`{"version":3,"mode":"blacklist","rules":"a.com\nb.com"}`), 0644); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode() != ModeBlacklist {
		t.Fatalf("迁移后模式应为 blacklist，实际 %q", s.Mode())
	}
	if s.BlacklistText() != "a.com\nb.com" || s.WhitelistText() != "" {
		t.Fatalf("旧版规则应只进入黑名单：blacklist=%q whitelist=%q", s.BlacklistText(), s.WhitelistText())
	}

	// 同时保存两份独立名单并切到白名单：黑名单原样保留，白名单独立生效
	if err := s.UpdateLists("x.com", "y.com\nz.com", ModeWhitelist); err != nil {
		t.Fatal(err)
	}
	if s.BlacklistText() != "x.com" || s.WhitelistText() != "y.com\nz.com" {
		t.Fatalf("两份名单应独立保存：blacklist=%q whitelist=%q", s.BlacklistText(), s.WhitelistText())
	}
	if s.RulesText() != "y.com\nz.com" {
		t.Fatalf("生效规则应为白名单，实际 %q", s.RulesText())
	}
	if !s.Blocked("x.com", "/") || s.Blocked("y.com", "/") {
		t.Fatal("白名单模式应只放行白名单内的 y.com，黑名单里的 x.com 不应放行")
	}

	// 重新加载：两份名单与模式都已持久化
	s2, err := NewStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Mode() != ModeWhitelist || s2.BlacklistText() != "x.com" || s2.WhitelistText() != "y.com\nz.com" {
		t.Fatalf("重载后不一致：mode=%q blacklist=%q whitelist=%q", s2.Mode(), s2.BlacklistText(), s2.WhitelistText())
	}

	// Update 且 mode 为空：只替换当前生效名单，另一份不动
	if err := s2.Update("y.com", ""); err != nil {
		t.Fatal(err)
	}
	if s2.BlacklistText() != "x.com" || s2.WhitelistText() != "y.com" {
		t.Fatalf("Update(空 mode) 不应改动另一份名单：blacklist=%q whitelist=%q", s2.BlacklistText(), s2.WhitelistText())
	}

	// 旧版单名单（白名单模式）→ 迁移到 whitelist
	file2 := filepath.Join(dir, "rules2.json")
	if err := os.WriteFile(file2, []byte(`{"version":1,"mode":"whitelist","rules":"k.com"}`), 0644); err != nil {
		t.Fatal(err)
	}
	s3, err := NewStore(file2)
	if err != nil {
		t.Fatal(err)
	}
	if s3.BlacklistText() != "" || s3.WhitelistText() != "k.com" || s3.Mode() != ModeWhitelist {
		t.Fatalf("旧版白名单迁移不正确：blacklist=%q whitelist=%q mode=%q", s3.BlacklistText(), s3.WhitelistText(), s3.Mode())
	}
}

// TestStoreDisabledRules 验证黑名单"勾选启用"：
// 取消勾选的规则保留在名单中但不参与匹配、不下发；重新勾选即恢复；旧版数据无 disabled 字段时全部启用。
func TestStoreDisabledRules(t *testing.T) {
	s, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLists("a.com\nb.com", "w.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	// 默认全部启用
	if !s.Blocked("a.com", "/") || !s.Blocked("b.com", "/") {
		t.Fatal("前置条件：名单内规则默认应全部启用")
	}
	// 取消勾选 a.com：名单文本不变，但 a.com 不再拦截、不下发
	if err := s.SetDisabledLists([]string{"a.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.BlacklistText(); got != "a.com\nb.com" {
		t.Fatalf("停用不应把规则从名单中删除，实际 %q", got)
	}
	if s.Blocked("a.com", "/") {
		t.Error("已取消勾选的 a.com 不应被拦截")
	}
	if !s.Blocked("b.com", "/") {
		t.Error("仍勾选的 b.com 应继续被拦截")
	}
	if got := s.RulesText(); got != "b.com" {
		t.Errorf("下发给客户端的名单应只含已启用规则，实际 %q", got)
	}
	if got := s.DisabledRules(ModeBlacklist); len(got) != 1 || got[0] != "a.com" {
		t.Errorf("DisabledRules 应为 [a.com]，实际 %v", got)
	}
	// 重新勾选恢复（传空切片 = 清空停用集合；传 nil = 保持原状）
	if err := s.SetDisabledLists([]string{}, []string{}); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("a.com", "/") {
		t.Error("重新勾选后 a.com 应恢复拦截")
	}
	// 不在名单里的 pattern 被忽略；删除规则时停用记录一并清理
	if err := s.SetDisabledLists([]string{"zzz.net", "b.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.DisabledRules(ModeBlacklist); len(got) != 1 || got[0] != "b.com" {
		t.Errorf("不在名单中的停用项应被忽略，实际 %v", got)
	}
	if err := s.UpdateLists("b.com", "w.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	if got := s.DisabledRules(ModeBlacklist); len(got) != 1 {
		t.Errorf("规则仍存在时停用状态应保留，实际 %v", got)
	}
	if err := s.UpdateLists("c.com", "w.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	if got := s.DisabledRules(ModeBlacklist); len(got) != 0 {
		t.Errorf("规则被删除后其停用记录应清理，实际 %v", got)
	}
	// 白名单独立：停用白名单规则后该域名不再被放行
	if err := s.UpdateLists("", "ok.com", ModeWhitelist); err != nil {
		t.Fatal(err)
	}
	if s.Blocked("ok.com", "/") {
		t.Fatal("前置条件：白名单内规则应放行")
	}
	if err := s.SetDisabledLists(nil, []string{"ok.com"}); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("ok.com", "/") {
		t.Error("取消勾选的白名单规则不应再放行")
	}
	// 持久化往返
	dir := t.TempDir()
	file := filepath.Join(dir, "rules.json")
	if err := s.UpdateLists("p.com\nq.com", "ok.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	s.file = file
	if err := s.SetDisabledLists([]string{"q.com"}, []string{"ok.com"}); err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Blocked("q.com", "/") || !s2.Blocked("p.com", "/") {
		t.Errorf("重载后勾选状态应保留：p.com 拦截=%v q.com 拦截=%v", s2.Blocked("p.com", "/"), s2.Blocked("q.com", "/"))
	}
	if got := s2.DisabledRules(ModeWhitelist); len(got) != 1 || got[0] != "ok.com" {
		t.Errorf("重载后白名单停用项应为 [ok.com]，实际 %v", got)
	}
	// 旧版数据（无 disabled 字段）→ 全部启用
	old := filepath.Join(dir, "old.json")
	if err := os.WriteFile(old, []byte(`{"version":1,"mode":"blacklist","blacklist":"a.com\nb.com"}`), 0644); err != nil {
		t.Fatal(err)
	}
	s3, err := NewStore(old)
	if err != nil {
		t.Fatal(err)
	}
	if !s3.Blocked("a.com", "/") || !s3.Blocked("b.com", "/") || len(s3.DisabledRules(ModeBlacklist)) != 0 {
		t.Error("旧版 rules.json 加载后应全部启用")
	}
}
