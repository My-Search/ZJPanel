package dbadmin

import (
	"strings"
	"testing"
)

// TestEnsureReadOnly 覆盖 MCP 只读校验：放行只读、拦下写与多语句。
// 这里不做 SQL 沙箱，只保证模型把 DDL/DML 当查询发时被明确拒绝。
func TestEnsureReadOnly(t *testing.T) {
	cases := []struct {
		name string
		kind string
		db   string
		sql  string
		ok   bool
	}{
		{"简单 select", "mysql", "", "SELECT * FROM users LIMIT 10", true},
		{"带小写与换行", "mysql", "", "select id, name\nfrom users", true},
		{"show 语句", "mysql", "", "SHOW TABLES", true},
		{"describe", "mysql", "", "DESCRIBE users", true},
		{"with cte", "postgres", "", "WITH t AS (SELECT 1) SELECT * FROM t", true},
		{"explain", "sqlite", "", "EXPLAIN QUERY PLAN SELECT 1", true},
		{"字段名含 update 字样", "mysql", "", "SELECT updated_at FROM users", true},
		{"字符串字面量含 delete", "mysql", "", "SELECT * FROM log WHERE action = 'delete'", true},
		{"行注释含 update", "mysql", "", "SELECT 1 -- update users\n", true},
		{"delete 语句", "mysql", "", "DELETE FROM users", false},
		{"update 语句", "mysql", "", "UPDATE users SET name='x'", false},
		{"drop 语句", "mysql", "", "DROP TABLE users", false},
		{"insert 语句", "mysql", "", "INSERT INTO users VALUES (1)", false},
		{"多语句", "mysql", "", "SELECT 1; DROP TABLE users", false},
		{"注释绕过", "mysql", "", "/* hi */ DROP TABLE users", false},
		{"字符串里藏写操作", "mysql", "", "SELECT * FROM t WHERE a = 'x' AND b IN (SELECT 1) /* update */", true},

		{"redis 只读", "redis", "db0", "GET foo", true},
		{"redis scan", "redis", "db0", "SCAN 0 COUNT 10", true},
		{"redis 写", "redis", "db0", "SET foo bar", false},
		{"redis del", "redis", "db0", "DEL foo", false},
		{"redis flush", "redis", "db0", "FLUSHALL", false},

		{"mongo find", "mongodb", "app", `{"find":"users","filter":{},"limit":5}`, true},
		{"mongo 缺库名", "mongodb", "", `{"find":"users"}`, false},
		{"mongo 写命令", "mongodb", "app", `{"delete":"users","deletes":[]}`, false},
		{"mongo $out", "mongodb", "app", `{"aggregate":"users","pipeline":[{"$out":"x"}],"cursor":{}}`, false},
		{"mongo 非法 JSON", "mongodb", "app", `not json`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ensureReadOnly(c.kind, c.db, c.sql)
			if c.ok && err != nil {
				t.Fatalf("应放行，实际报错: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatalf("应拒绝，实际放行: %s", c.sql)
			}
		})
	}
}

// TestStripSQLNoise 去掉注释与字面量后，写关键字扫描不应被字符串内容干扰。
func TestStripSQLNoise(t *testing.T) {
	got := stripSQLNoise("SELECT 'drop table x' -- update\n/* delete */ FROM t")
	words := strings.FieldsFunc(got, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_')
	})
	for _, w := range words {
		switch strings.ToLower(w) {
		case "drop", "update", "delete":
			t.Fatalf("噪声未剥离干净: %q", got)
		}
	}
}
