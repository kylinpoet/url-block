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
