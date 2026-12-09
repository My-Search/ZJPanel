package dbadmin

// MCP 只读工具：面板 UI 的库表浏览/结构/SQL 控制台早已存在，这里把其中最常用的
// 只读部分开放给 AI 运维（与 docs/design-mcp-ops-v2.md §6.9 的 db_admin 只读集合对齐）。
// 写操作（建库删库、行编辑、DDL、Redis 写、Mongo 写）一律不开放：
// MCP 侧无法像 UI 那样逐字段确认影响面，误删代价过高。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// mcpMaxRows MCP 只读查询返回的最大行数：模型上下文有限，整表返回会挤掉其它上下文。
const mcpMaxRows = 200

// mcpErr 把错误本地化为当前语言文本（MCP 侧没有 HTTP 响应头，用 LastSeen）。
func mcpErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(i18n.LocalizeDetail(i18n.LastSeen(), err))
}

// registerMCP 注册数据库管理的只读 MCP 工具。
// 单工具 + action 形态：库/表/结构/查询同属「看一眼数据库」这一个运维意图，
// 拆成多个工具只会让工具表膨胀。
func (p *Plugin) registerMCP(ctx sdk.Context) {
	ctx.RegisterMCPToolWithOptions("query", "数据库只读查询（连接/库/表/结构/SQL）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type":        "string",
					"enum":        []string{"connections", "databases", "tables", "schema", "query"},
					"description": "connections 列连接；databases 列库；tables 列表；schema 看结构；query 执行只读语句",
				},
				"conn":     map[string]any{"type": "string", "description": "连接 ID（connections 返回的 id）"},
				"database": map[string]any{"type": "string", "description": "库名；Redis 传 db0/db1…，Mongo 必填"},
				"table":    map[string]any{"type": "string", "description": "表/集合名（schema 必填）"},
				"sql":      map[string]any{"type": "string", "description": "只读语句（query 必填）：SQL / Redis 命令 / Mongo JSON 命令"},
			},
			"required":             []string{"action"},
			"additionalProperties": false,
		},
		sdk.MCPToolOptions{
			Category: "db",
			Mutating: false,
			Actions: map[string]sdk.MCPActionSpec{
				"connections": {Desc: "列出连接（不含密码）"},
				"databases":   {Desc: "列出连接下的库"},
				"tables":      {Desc: "列出库内的表/集合"},
				"schema":      {Desc: "读取表/集合结构与建表语句"},
				"query":       {Desc: "执行只读语句，最多返回 200 行"},
			},
		},
		func(args map[string]any) (string, error) {
			return p.mcpQuery(args)
		})
}

// mcpQuery 按 action 分发只读查询。
func (p *Plugin) mcpQuery(args map[string]any) (string, error) {
	action := strings.TrimSpace(argStr(args, "action"))
	switch action {
	case "connections":
		return p.mcpListConns()
	case "databases", "tables", "schema", "query":
	default:
		return "", mcpErr(i18n.E("plugin.dbadmin.error.unknown_action", map[string]any{"action": action}))
	}

	connID := strings.TrimSpace(argStr(args, "conn"))
	if connID == "" {
		return "", mcpErr(i18n.E("plugin.dbadmin.error.conn_required", map[string]any{"action": action}))
	}
	c := p.findConn(connID)
	if c == nil {
		return "", mcpErr(i18n.E("plugin.dbadmin.error.conn_not_found_detail", map[string]any{"id": connID}))
	}
	db := strings.TrimSpace(argStr(args, "database"))
	table := strings.TrimSpace(argStr(args, "table"))

	switch action {
	case "databases":
		ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
		defer cancel()
		names, err := p.listDatabases(ctx, c)
		if err != nil {
			return "", err
		}
		return mcpJSON(map[string]any{"ok": true, "conn": connID, "databases": names})

	case "tables":
		if !validName(db) {
			return "", mcpErr(i18n.E("plugin.dbadmin.error.database_param_invalid", nil))
		}
		ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
		defer cancel()
		tables, err := p.listTables(ctx, c, db)
		if err != nil {
			return "", err
		}
		return mcpJSON(map[string]any{"ok": true, "conn": connID, "database": db, "tables": tables})

	case "schema":
		if !validName(db) || !validName(table) {
			return "", mcpErr(i18n.E("plugin.dbadmin.error.database_table_param_invalid", nil))
		}
		ctx, cancel := context.WithTimeout(context.Background(), metaTimeout)
		defer cancel()
		s, err := p.tableSchema(ctx, c, db, table)
		if err != nil {
			return "", err
		}
		return mcpJSON(map[string]any{"ok": true, "conn": connID, "database": db, "table": table, "schema": s})

	default: // query
		sqlText := strings.TrimSpace(argStr(args, "sql"))
		if sqlText == "" {
			return "", mcpErr(i18n.E("plugin.dbadmin.error.sql_required", nil))
		}
		if err := ensureReadOnly(c.Type, db, sqlText); err != nil {
			return "", mcpErr(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		res, err := p.execQuery(ctx, queryBody{Conn: connID, Database: db, SQL: sqlText}, mcpMaxRows)
		if err != nil {
			return "", mcpErr(err)
		}
		out := map[string]any{
			"ok": true, "conn": connID, "database": db,
			"columns": res.Columns, "rows": res.Rows,
			"rowsAffected": res.RowsAffected, "elapsed": res.Elapsed,
		}
		if res.Truncated {
			out["truncated"] = true
			out["hint"] = i18n.T(i18n.LastSeen(), "plugin.dbadmin.error.result_truncated", map[string]any{"max": mcpMaxRows})
		}
		return mcpJSON(out)
	}
}

// mcpListConns 列出连接（不含密码）。
func (p *Plugin) mcpListConns() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, 0, len(p.conns))
	for id, c := range p.conns {
		out = append(out, map[string]any{
			"id": id, "name": c.Name, "type": c.Type, "host": c.Host, "port": c.Port,
			"user": c.User, "database": c.Database, "path": c.Path,
		})
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]["id"]) < fmt.Sprint(out[j]["id"]) })
	return mcpJSON(out)
}

func mcpJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func argStr(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

// ---- 只读语句校验 ----
// 目标不是做 SQL 沙箱（真正防注入仍靠连接权限），而是拦住模型把 DDL/DML 当查询发的
// 典型误用：DROP/UPDATE/INSERT/CREATE 等在 MCP 侧没有影响面确认，代价不对称。

// sqlWriteKeywords 出现即视为写操作（已剔除字符串字面量与注释）。
var sqlWriteKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "drop": true, "alter": true,
	"create": true, "truncate": true, "grant": true, "revoke": true, "merge": true,
	"replace": true, "into": true, "call": true, "exec": true, "execute": true,
	"rename": true, "set": true, "lock": true, "unlock": true, "commit": true,
	"rollback": true, "savepoint": true, "vacuum": true, "analyze": true,
	"attach": true, "detach": true, "load": true, "copy": true, "import": true,
}

// sqlReadStarters 允许作为首关键字（WITH 开头的 CTE 也会被写关键字扫描兜住）。
var sqlReadStarters = map[string]bool{
	"select": true, "show": true, "desc": true, "describe": true,
	"explain": true, "with": true, "values": true, "table": true, "pragma": true,
}

// redisReadCommands Redis 只读命令白名单（写命令一律拒绝）。
var redisReadCommands = map[string]bool{
	"get": true, "mget": true, "strlen": true, "type": true, "ttl": true, "pttl": true,
	"exists": true, "scan": true, "keys": true, "dbsize": true, "info": true, "time": true,
	"hget": true, "hmget": true, "hgetall": true, "hkeys": true, "hvals": true, "hlen": true,
	"hexists": true, "hscan": true, "lrange": true, "llen": true, "lindex": true,
	"smembers": true, "scard": true, "sismember": true, "sscan": true,
	"zrange": true, "zrangebyscore": true, "zcard": true, "zscore": true, "zscan": true,
	"xrange": true, "xlen": true, "xinfo": true, "memory": true, "object": true,
	"geopos": true, "geodist": true, "pfcount": true, "randomkey": true,
}

// mongoReadCommands Mongo 只读命令白名单（聚合里的 $out/$merge 单独拦）。
var mongoReadCommands = map[string]bool{
	"find": true, "aggregate": true, "count": true, "distinct": true, "explain": true,
	"listcollections": true, "listindexes": true, "listdatabases": true,
	"dbstats": true, "collstats": true, "geosearch": true, "buildinfo": true,
}

// ensureReadOnly 按数据库类型校验语句只读。
func ensureReadOnly(kind, database, sqlText string) error {
	switch kind {
	case "redis":
		args := splitCommand(sqlText)
		if len(args) == 0 {
			return i18n.E("plugin.dbadmin.error.command_empty", nil)
		}
		cmd := strings.ToLower(args[0])
		if !redisReadCommands[cmd] {
			return i18n.E("plugin.dbadmin.error.redis_cmd_denied", map[string]any{"cmd": cmd})
		}
		return nil
	case "mongodb":
		raw := strings.TrimSpace(sqlText)
		lower := strings.ToLower(raw)
		if strings.Contains(lower, `"$out"`) || strings.Contains(lower, `"$merge"`) {
			return i18n.E("plugin.dbadmin.error.mongo_out_merge_denied", nil)
		}
		cmd, err := mongoCommandName(raw)
		if err != nil {
			return err
		}
		if !mongoReadCommands[strings.ToLower(cmd)] {
			return i18n.E("plugin.dbadmin.error.mongo_cmd_denied", map[string]any{"cmd": cmd})
		}
		if database == "" {
			return i18n.E("plugin.dbadmin.error.mongo_db_required", nil)
		}
		return nil
	}

	// 关系型：先剥掉注释与字符串字面量，避免把 'update' 这类数据当成关键字。
	clean := strings.TrimRight(stripSQLNoise(sqlText), " \t\r\n;")
	if strings.Contains(clean, ";") {
		return i18n.E("plugin.dbadmin.error.multi_statement_denied", nil)
	}
	fields := strings.Fields(clean)
	if len(fields) == 0 {
		return i18n.E("plugin.dbadmin.error.statement_empty", nil)
	}
	first := strings.Trim(fields[0], "(")
	if !sqlReadStarters[strings.ToLower(first)] {
		return i18n.E("plugin.dbadmin.error.readonly_denied", map[string]any{"first": first})
	}
	for _, tok := range strings.FieldsFunc(clean, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_')
	}) {
		if sqlWriteKeywords[strings.ToLower(tok)] {
			return i18n.E("plugin.dbadmin.error.write_keyword_denied", map[string]any{"keyword": strings.ToLower(tok)})
		}
	}
	return nil
}

// mongoCommandName 取 Mongo 命令名。命令名是文档的第一个 key（顺序有意义），
// 不能用 map 解码（会丢顺序、且会把 limit/filter 等参数当命令名）。
func mongoCommandName(raw string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return "", i18n.E("plugin.dbadmin.error.json_object_required", map[string]any{"detail": err.Error()})
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return "", i18n.E("plugin.dbadmin.error.json_object_only", nil)
	}
	tok, err = dec.Token()
	if err != nil {
		return "", i18n.E("plugin.dbadmin.error.json_object_required", map[string]any{"detail": err.Error()})
	}
	key, ok := tok.(string)
	if !ok || strings.TrimSpace(key) == "" {
		return "", i18n.E("plugin.dbadmin.error.json_field_missing", nil)
	}
	return key, nil
}

// stripSQLNoise 去掉行注释、块注释与引号字面量，只留下结构性的 SQL 文本。
func stripSQLNoise(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i++
			b.WriteByte(' ')
		case c == '\'' || c == '"' || c == '`':
			quote := c
			i++
			for i < len(s) {
				if s[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if s[i] == quote {
					// SQL 里 '' 表示转义的单引号
					if i+1 < len(s) && s[i+1] == quote {
						i += 2
						continue
					}
					break
				}
				i++
			}
			b.WriteString(" '' ")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
