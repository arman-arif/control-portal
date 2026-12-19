package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// Output of mysql --xml from MariaDB 10.6, control character included.
const sampleXML = "<?xml version=\"1.0\"?>\n\n" +
	"<resultset statement=\"SELECT * FROM keel_probe\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\">\n" +
	"  <row>\n\t<field name=\"id\">1</field>\n\t<field name=\"s\">a\x01&lt;&amp;&gt;&quot;\\\ttab\nnl ü</field>\n" +
	"\t<field name=\"b\">0xFF00</field>\n\t<field name=\"n\" xsi:nil=\"true\" />\n  </row>\n\n" +
	"  <row>\n\t<field name=\"id\">2</field>\n\t<field name=\"s\">NULL</field>\n\t<field name=\"b\" xsi:nil=\"true\" />\n" +
	"\t<field name=\"n\"></field>\n  </row>\n</resultset>\n" +
	"<?xml version=\"1.0\"?>\n\n" +
	"<resultset statement=\"SELECT 1 AS one, 2 AS `two&quot;x&lt;`\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\">\n" +
	"  <row>\n\t<field name=\"one\">1</field>\n\t<field name=\"two&quot;x&lt;\">2</field>\n  </row>\n</resultset>\n" +
	"<?xml version=\"1.0\"?>\n\n" +
	"<resultset statement=\"SELECT * FROM keel_probe WHERE id &gt; 5\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\"></resultset>\n"

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestParseMySQLXML(t *testing.T) {
	res, err := parseMySQLXML(strings.NewReader(sampleXML))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sets) != 3 || res.Truncated {
		t.Fatalf("%d sets", len(res.Sets))
	}
	s := res.Sets[0]
	if strings.Join(s.Columns, ",") != "id,s,b,n" || len(s.Rows) != 2 {
		t.Fatalf("set 0: %v, %d rows", s.Columns, len(s.Rows))
	}
	if got := str(s.Rows[0][1]); got != "a\x01<&>\"\\\ttab\nnl ü" {
		t.Errorf("value %q", got)
	}
	if s.Rows[0][3] != nil || str(s.Rows[1][1]) != "NULL" || s.Rows[1][2] != nil || str(s.Rows[1][3]) != "" || str(s.Rows[0][2]) != "0xFF00" {
		t.Errorf("NULLs and empties: %q %q %q %q", str(s.Rows[0][3]), str(s.Rows[1][1]), str(s.Rows[1][2]), str(s.Rows[1][3]))
	}
	if res.Sets[1].Statement != "SELECT 1 AS one, 2 AS `two\"x<`" || res.Sets[1].Columns[1] != "two\"x<" {
		t.Errorf("set 1: %+v", res.Sets[1])
	}
	if e := res.Sets[2]; e.Statement != "SELECT * FROM keel_probe WHERE id > 5" || len(e.Rows) != 0 || e.Columns == nil {
		t.Errorf("empty set: %+v", e)
	}
	// A cut-off document is an error, with what was read so far.
	if res, err := parseMySQLXML(strings.NewReader(sampleXML[:200])); err == nil || len(res.Sets) != 1 {
		t.Errorf("cut off: %v, %d sets", err, len(res.Sets))
	}
}

func xmlSet(rows int, value string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\"?>\n<resultset statement=\"SELECT\" xmlns:xsi=\"x\">\n")
	for i := range rows {
		fmt.Fprintf(&b, "  <row>\n\t<field name=\"i\">%d</field>\n\t<field name=\"v\">%s</field>\n  </row>\n", i, value)
	}
	b.WriteString("</resultset>\n")
	return b.String()
}

func TestParseMySQLXMLLimits(t *testing.T) {
	// Rows past the limit are dropped, and later statements still read.
	res, err := parseMySQLXML(strings.NewReader(xmlSet(protocol.MaxDBRows+500, "x") + xmlSet(2, "y")))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sets) != 2 || len(res.Sets[0].Rows) != protocol.MaxDBRows || !res.Sets[0].Truncated || len(res.Sets[1].Rows) != 2 || res.Sets[1].Truncated {
		t.Fatalf("rows: %d %v, %d", len(res.Sets[0].Rows), res.Sets[0].Truncated, len(res.Sets[1].Rows))
	}
	// Long values are clipped on a character boundary.
	long := strings.Repeat("é", protocol.MaxDBCell) // 2 bytes each
	res, _ = parseMySQLXML(strings.NewReader(xmlSet(1, long)))
	v := str(res.Sets[0].Rows[0][1])
	if len(v) != protocol.MaxDBCell || !strings.HasPrefix(long, v) || len(res.Sets[0].Clipped) != 1 || res.Sets[0].Clipped[0] != [2]int{0, 1} {
		t.Fatalf("clipped to %d bytes, %v", len(v), res.Sets[0].Clipped)
	}
	// All values together stop at MaxDBResultData.
	res, _ = parseMySQLXML(strings.NewReader(xmlSet(100, strings.Repeat("z", 10<<10))))
	data := 0
	for _, r := range res.Sets[0].Rows {
		data += len(str(r[1]))
	}
	if !res.Truncated || data > protocol.MaxDBResultData+(10<<10) {
		t.Fatalf("data %d, truncated %v", data, res.Truncated)
	}
	// Whatever the escaping, the result fits a message.
	res, _ = parseMySQLXML(strings.NewReader(xmlSet(900, strings.Repeat("\x01", 500))))
	fitResult(&res, 200<<10)
	if b, _ := json.Marshal(res); len(b) > 200<<10 || !res.Truncated || len(res.Sets[0].Rows) == 0 {
		t.Fatalf("fit: %d bytes, %d rows", len(b), len(res.Sets[0].Rows))
	}
}

func TestDBQueryJob(t *testing.T) {
	var gotArgs []string
	var gotSQL string
	output, stderr, exit := sampleXML, "", error(nil)
	defer func(s func(context.Context, []string, string) (io.Reader, func() (string, error), error), m func(context.Context) bool) {
		startMySQL, isMariaDB = s, m
	}(startMySQL, isMariaDB)
	isMariaDB = func(context.Context) bool { return true }
	startMySQL = func(_ context.Context, args []string, sql string) (io.Reader, func() (string, error), error) {
		gotArgs, gotSQL = args, sql
		return strings.NewReader(output), func() (string, error) { return stderr, exit }, nil
	}
	run := func(q protocol.DBQuery) (protocol.JobResult, protocol.DBQueryResult) {
		params, _ := json.Marshal(q)
		jr := runDBQueryJob(context.Background(), protocol.Job{Action: protocol.ActionDBQuery, Params: params})
		var res protocol.DBQueryResult
		json.Unmarshal(jr.Result, &res)
		return jr, res
	}

	jr, res := run(protocol.DBQuery{Database: "shop", SQL: "SELECT 1"})
	if !jr.OK || len(res.Sets) != 3 || gotSQL != "SELECT 1" {
		t.Fatalf("%+v", jr)
	}
	// Client commands and LOCAL INFILE stay off; the time limit is set.
	for _, want := range []string{"--binary-mode", "--local-infile=0", "--quick", "--xml", "--database=shop", "--init-command=SET SESSION max_statement_time=30"} {
		if !slices.Contains(gotArgs, want) {
			t.Errorf("args %v lack %s", gotArgs, want)
		}
	}
	if args := mysqlQueryArgs("shop", false); !slices.Contains(args, "--init-command=SET SESSION max_execution_time=30000") {
		t.Errorf("MySQL args %v", args)
	}

	// A failing statement keeps the sets before it.
	output, exit = sampleXML[:strings.Index(sampleXML, "<?xml version=\"1.0\"?>\n\n<resultset statement=\"SELECT 1")], errors.New("exit status 1")
	stderr = "--------------\nSELEC bad\n--------------\n\nERROR 1064 (42000) at line 2: You have an error in your SQL syntax\n"
	jr, res = run(protocol.DBQuery{Database: "shop", SQL: "SELECT * FROM t; SELEC bad"})
	if !jr.OK || len(res.Sets) != 1 || res.Error != "ERROR 1064 (42000) at line 2: You have an error in your SQL syntax" {
		t.Fatalf("%+v %q", jr, res.Error)
	}

	for _, bad := range []protocol.DBQuery{{Database: "mysql", SQL: "SELECT 1"}, {Database: "shop"}, {Database: "shop", SQL: strings.Repeat("x", protocol.MaxDBQuerySQL+1)}} {
		if jr, _ := run(bad); jr.OK {
			t.Errorf("%+v accepted", bad)
		}
	}
}
