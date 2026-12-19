package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
	"github.com/coder/websocket"
)

func ptr(s string) *string { return &s }

func TestRowChangeSQL(t *testing.T) {
	cols := []dbColumn{
		{Name: "id", Editable: true},
		{Name: "na`me", Editable: true, Nullable: true},
		{Name: "data", Binary: true, Editable: true, Nullable: true},
		{Name: "total", Editable: false},
	}
	pk := []string{"id"}
	for _, tc := range []struct {
		in   rowChange
		want string
	}{
		{rowChange{Op: "insert", Values: map[string]*string{"id": ptr("7"), "na`me": ptr("O'Brien\\"), "data": ptr("0xFF00")}},
			"INSERT INTO `t``x` (`data`, `id`, `na``me`) VALUES (X'FF00', CONVERT(X'37' USING utf8mb4), CONVERT(X'4f27427269656e5c' USING utf8mb4))"},
		{rowChange{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"na`me": nil, "data": ptr("")}},
			"UPDATE `t``x` SET `data` = X'', `na``me` = NULL WHERE `id` = CONVERT(X'37' USING utf8mb4) LIMIT 1"},
		{rowChange{Op: "delete", Key: map[string]*string{"id": ptr("7")}},
			"DELETE FROM `t``x` WHERE `id` = CONVERT(X'37' USING utf8mb4) LIMIT 1"},
	} {
		got, err := rowChangeSQL("t`x", cols, pk, tc.in)
		if err != nil || got != tc.want+";\nSELECT ROW_COUNT() AS affected" {
			t.Errorf("%s:\n got %q %v\nwant %q", tc.in.Op, got, err, tc.want)
		}
	}
	for _, bad := range []rowChange{
		{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"total": ptr("1")}}, // not editable
		{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"nope": ptr("1")}},
		{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"id": nil}},            // NOT NULL
		{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"data": ptr("0xF")}},   // odd hex
		{Op: "update", Key: map[string]*string{"id": ptr("7")}, Values: map[string]*string{"data": ptr("'; --")}}, // not hex
		{Op: "update", Key: map[string]*string{"id": ptr("7")}},                                                   // nothing
		{Op: "update", Values: map[string]*string{"na`me": ptr("x")}},                                             // no key
		{Op: "delete", Key: map[string]*string{"id": ptr("7"), "na`me": ptr("x")}},
		{Op: "drop"},
	} {
		if sql, err := rowChangeSQL("t", cols, pk, bad); err == nil {
			t.Errorf("%+v gave %s", bad, sql)
		}
	}
	if _, err := rowChangeSQL("t", cols, nil, rowChange{Op: "delete", Key: map[string]*string{"id": ptr("1")}}); err == nil {
		t.Error("delete without a primary key")
	}
}

func set(cols []string, rows ...[]*string) protocol.DBResultSet {
	if rows == nil {
		rows = [][]*string{}
	}
	return protocol.DBResultSet{Columns: cols, Rows: rows}
}

func TestDatabaseBrowser(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	serverID := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	agent.conn.SetReadLimit(1 << 20)
	agent.send(t, protocol.TypeInventory, "", protocol.Inventory{MySQL: "10.6.23"})
	var made struct {
		Database store.Database `json:"database"`
	}
	eventually(t, func() bool {
		return c.do("POST", fmt.Sprintf("/api/servers/%d/databases", serverID), map[string]any{"name": "shop"}, &made) == 202
	})
	base := fmt.Sprintf("/api/databases/%d", made.Database.ID)
	if code := c.do("GET", base+"/tables", nil, nil); code != 409 {
		t.Fatalf("browse while creating = %d", code)
	}

	// The fake agent answers db.query by what the SQL asks.
	var mu sync.Mutex
	var queries []string
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			_, data, err := agent.conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.Envelope
			var job protocol.Job
			json.Unmarshal(data, &env)
			json.Unmarshal(env.Data, &job)
			reply := protocol.JobResult{OK: true}
			if job.Action == protocol.ActionDBQuery {
				var q protocol.DBQuery
				json.Unmarshal(job.Params, &q)
				mu.Lock()
				queries = append(queries, q.SQL)
				mu.Unlock()
				var res protocol.DBQueryResult
				switch sql := q.SQL; {
				case q.Database != "shop":
					res.Error = "wrong database " + q.Database
				case strings.Contains(sql, "information_schema.TABLES"):
					res.Sets = []protocol.DBResultSet{set([]string{"TABLE_NAME"}, []*string{ptr("posts"), ptr("BASE TABLE"), ptr("InnoDB"), ptr("2"), ptr("32768")})}
				case strings.Contains(sql, "information_schema.COLUMNS") && strings.Contains(sql, "X'706f737473'"): // posts
					res.Sets = []protocol.DBResultSet{
						set([]string{"COLUMN_NAME"},
							[]*string{ptr("id"), ptr("int(11)"), ptr("int"), ptr("NO"), ptr("PRI"), nil, ptr("auto_increment")},
							[]*string{ptr("title"), ptr("varchar(255)"), ptr("varchar"), ptr("YES"), ptr(""), ptr("NULL"), ptr("")},
							[]*string{ptr("body"), ptr("blob"), ptr("blob"), ptr("YES"), ptr(""), nil, ptr("")},
							[]*string{ptr("slug"), ptr("varchar(255)"), ptr("varchar"), ptr("YES"), ptr(""), nil, ptr("VIRTUAL GENERATED")}),
						set([]string{"COLUMN_NAME"}, []*string{ptr("id")}),
					}
				case strings.Contains(sql, "information_schema.COLUMNS"):
					res.Sets = []protocol.DBResultSet{set(nil), set(nil)}
				case strings.HasPrefix(sql, "SELECT * FROM `posts`"):
					rows := [][]*string{}
					for i := range 101 {
						rows = append(rows, []*string{ptr(fmt.Sprint(i + 1)), ptr("hello"), nil, ptr("hello")})
					}
					res.Sets = []protocol.DBResultSet{set([]string{"id", "title", "body", "slug"}, rows...)}
				case strings.Contains(sql, "ROW_COUNT()"):
					n := "1"
					if strings.Contains(sql, "X'3939'") { // id 99
						n = "0"
					}
					res.Sets = []protocol.DBResultSet{set([]string{"affected"}, []*string{&n})}
				default: // the SQL box
					res.Sets = []protocol.DBResultSet{set([]string{"1"}, []*string{ptr("1")})}
					res.Error = "ERROR 1064 (42000) at line 2: You have an error in your SQL syntax"
				}
				reply.Result, _ = json.Marshal(res)
			}
			b, _ := protocol.Encode(protocol.TypeJobResult, env.ID, reply)
			agent.conn.Write(ctx, websocket.MessageText, b)
		}
	}()
	lastSQL := func() string {
		mu.Lock()
		defer mu.Unlock()
		return queries[len(queries)-1]
	}
	status := func() string {
		var list struct {
			Databases []store.Database `json:"databases"`
		}
		c.do("GET", fmt.Sprintf("/api/servers/%d/databases", serverID), nil, &list)
		return list.Databases[0].Status
	}
	eventually(t, func() bool { return status() == store.DBActive })

	var tables struct {
		Tables []struct {
			Name string `json:"name"`
			Rows int64  `json:"rows"`
			Size int64  `json:"size"`
		} `json:"tables"`
	}
	if code := c.do("GET", base+"/tables", nil, &tables); code != 200 || len(tables.Tables) != 1 || tables.Tables[0].Name != "posts" || tables.Tables[0].Size != 32768 {
		t.Fatalf("tables = %d %+v", code, tables)
	}

	// Rows come a page at a time, in primary key order.
	var page struct {
		Columns    []dbColumn  `json:"columns"`
		PrimaryKey []string    `json:"primary_key"`
		Rows       [][]*string `json:"rows"`
		More       bool        `json:"more"`
	}
	if code := c.do("GET", base+"/tables/posts/rows?offset=200", nil, &page); code != 200 || len(page.Rows) != 100 || !page.More || page.PrimaryKey[0] != "id" {
		t.Fatalf("rows = %d, %d rows, more %v", code, len(page.Rows), page.More)
	}
	if got := lastSQL(); got != "SELECT * FROM `posts` ORDER BY `id` LIMIT 101 OFFSET 200" {
		t.Fatalf("rows SQL %q", got)
	}
	if !page.Columns[2].Binary || page.Columns[3].Editable || !page.Columns[1].Editable || page.Columns[0].Nullable {
		t.Fatalf("columns %+v", page.Columns)
	}
	c.do("GET", base+"/tables/posts/rows?order=title&desc=1", nil, nil)
	if got := lastSQL(); !strings.Contains(got, "ORDER BY `title` DESC") {
		t.Fatalf("sorted SQL %q", got)
	}
	for url, want := range map[string]int{
		base + "/tables/posts/rows?order=nope": 400,
		base + "/tables/missing/rows":          404,
		"/api/databases/999/tables":            404,
	} {
		if code := c.do("GET", url, nil, nil); code != want {
			t.Errorf("GET %s = %d, want %d", url, code, want)
		}
	}

	// Row edits.
	rows := base + "/tables/posts/rows"
	if code := c.do("POST", rows, map[string]any{"op": "update", "key": map[string]any{"id": "5"}, "values": map[string]any{"title": "secret title", "body": "0x00ff"}}, nil); code != 200 {
		t.Fatalf("update = %d", code)
	}
	if got := lastSQL(); !strings.HasPrefix(got, "UPDATE `posts` SET `body` = X'00ff', `title` = CONVERT(") || strings.Contains(got, "secret") {
		t.Fatalf("update SQL %q", got)
	}
	if code := c.do("POST", rows, map[string]any{"op": "update", "key": map[string]any{"id": "5"}, "values": map[string]any{"slug": "x"}}, nil); code != 400 {
		t.Fatalf("update generated column = %d", code)
	}
	if code := c.do("POST", rows, map[string]any{"op": "delete", "key": map[string]any{"id": "99"}}, nil); code != 404 {
		t.Fatalf("delete missing row = %d", code)
	}
	if code := c.do("POST", rows, map[string]any{"op": "insert", "values": map[string]any{"title": "new"}}, nil); code != 200 {
		t.Fatalf("insert = %d", code)
	}

	// The SQL box returns sets and the error together.
	var res protocol.DBQueryResult
	if code := c.do("POST", base+"/sql", map[string]any{"sql": "SELECT 1; SELEC 2 -- password='hunter2'"}, &res); code != 200 || len(res.Sets) != 1 || !strings.HasPrefix(res.Error, "ERROR 1064") {
		t.Fatalf("sql = %d %+v", code, res)
	}
	if code := c.do("POST", base+"/sql", map[string]any{"sql": "  "}, nil); code != 400 {
		t.Fatalf("empty sql = %d", code)
	}

	// The history names tables and operations, never values or SQL.
	var history []store.Job
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", serverID), nil, &history)
	ops := map[string]bool{}
	for _, j := range history {
		if j.Action != protocol.ActionDBQuery {
			continue
		}
		var p map[string]any
		json.Unmarshal(j.Params, &p)
		ops[fmt.Sprint(p["op"])] = true
		if strings.Contains(string(j.Params), "secret") || strings.Contains(string(j.Params), "hunter2") || strings.Contains(string(j.Params), "SELECT") {
			t.Errorf("history has values: %s", j.Params)
		}
		if p["op"] == "sql" && j.Status != store.JobFailed {
			t.Errorf("a failed SQL box run recorded as %s", j.Status)
		}
	}
	for _, want := range []string{"update", "delete", "insert", "sql"} {
		if !ops[want] {
			t.Errorf("%s not in history", want)
		}
	}
	// The database itself stays active.
	if s := status(); s != store.DBActive {
		t.Fatalf("database is %s", s)
	}
}
