package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// mysqlQueryArgs are the mysql client's arguments for the database browser.
// --binary-mode turns off client commands (\! and system run a shell as
// root, source and tee touch files) and --local-infile=0 turns off LOAD DATA
// LOCAL, which would read any file as root; the SQL box must only reach the
// database server. --quick streams rows instead of holding them in memory.
func mysqlQueryArgs(database string, mariadb bool) []string {
	limit := fmt.Sprintf("SET SESSION max_execution_time=%d", protocol.DBQueryTimeout*1000) // MySQL, SELECT only
	if mariadb {
		limit = fmt.Sprintf("SET SESSION max_statement_time=%d", protocol.DBQueryTimeout)
	}
	return []string{"--protocol=socket", "--user=root", "--xml", "--quick", "--binary-mode", "--binary-as-hex",
		"--local-infile=0", "--init-command=" + limit, "--database=" + database}
}

// isMariaDB tells the two clients apart; they name the statement time
// limit differently.
var isMariaDB = func(ctx context.Context) bool {
	out, _ := exec.CommandContext(ctx, "mysql", "--version").Output()
	return bytes.Contains(out, []byte("MariaDB"))
}

// startMySQL runs the client with sql on stdin; a variable for tests.
var startMySQL = func(ctx context.Context, args []string, sql string) (io.Reader, func() (string, error), error) {
	cmd := exec.CommandContext(ctx, "mysql", args...)
	cmd.Env = commandEnv()
	cmd.Stdin = strings.NewReader(sql)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("mysql: %w", err)
	}
	return stdout, func() (string, error) { err := cmd.Wait(); return stderr.String(), err }, nil
}

func runDBQueryJob(ctx context.Context, job protocol.Job) protocol.JobResult {
	var q protocol.DBQuery
	if err := json.Unmarshal(job.Params, &q); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := q.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(protocol.DBQueryTimeout+20)*time.Second)
	defer cancel()
	stdout, wait, err := startMySQL(ctx, mysqlQueryArgs(q.Database, isMariaDB(ctx)), q.SQL)
	if err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	res, perr := parseMySQLXML(stdout)
	io.Copy(io.Discard, stdout) // let the client finish if parsing stopped early
	stderr, werr := wait()
	switch {
	case ctx.Err() != nil:
		res.Error = fmt.Sprintf("the query took longer than %d seconds and was stopped", protocol.DBQueryTimeout+20)
	case werr != nil:
		res.Error = mysqlError(stderr, werr)
	case perr != nil:
		res.Error = "reading the result: " + perr.Error()
	}
	fitResult(&res, 900<<10)
	out, _ := json.Marshal(res)
	return protocol.JobResult{OK: true, Result: out}
}

// mysqlError picks the client's error lines out of its output.
func mysqlError(stderr string, err error) string {
	var lines []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "ERROR") {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	if len(lines) == 0 {
		if s := strings.TrimSpace(stderr); s != "" {
			return "mysql: " + lastLines(s, 3)
		}
		return "mysql: " + err.Error()
	}
	return strings.Join(lines, "\n")
}

func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// fitResult drops rows from the end until the result fits in a WebSocket
// message, however its values escape in JSON.
func fitResult(res *protocol.DBQueryResult, limit int) {
	for {
		b, _ := json.Marshal(res)
		if len(b) <= limit {
			return
		}
		res.Truncated = true
		cut := false
		for i := len(res.Sets) - 1; i >= 0 && !cut; i-- {
			s := &res.Sets[i]
			if n := len(s.Rows); n > 0 {
				s.Rows = s.Rows[:n-max(1, n/10)]
				s.Truncated, cut = true, true
				var kept [][2]int
				for _, c := range s.Clipped {
					if c[0] < len(s.Rows) {
						kept = append(kept, c)
					}
				}
				s.Clipped = kept
			}
		}
		if !cut {
			return // nothing left to drop
		}
	}
}

// parseMySQLXML reads the mysql client's --xml output. Encoding/xml can't:
// the client writes control characters as they are, and a document per
// result set. The format is fixed, and <, > and " in values and names are
// escaped, so a tag always ends at the next >.
func parseMySQLXML(r io.Reader) (protocol.DBQueryResult, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	res := protocol.DBQueryResult{Sets: []protocol.DBResultSet{}}
	var set *protocol.DBResultSet
	var row []*string
	data := 0
	for {
		if _, _, err := readUntil(br, '<', 0); err != nil {
			if errors.Is(err, io.EOF) {
				return res, nil
			}
			return res, err
		}
		tagBytes, clipped, err := readUntil(br, '>', 1<<20)
		if err != nil || clipped {
			return res, errors.New("malformed output")
		}
		tag := string(tagBytes)
		switch {
		case strings.HasPrefix(tag, "?"):
		case strings.HasPrefix(tag, "resultset"):
			res.Sets = append(res.Sets, protocol.DBResultSet{Statement: strings.TrimSpace(xmlAttr(tag, "statement")), Columns: []string{}, Rows: [][]*string{}})
			set = &res.Sets[len(res.Sets)-1]
			if strings.HasSuffix(tag, "/") {
				set = nil
			}
		case tag == "/resultset":
			set = nil
		case tag == "row":
			row = []*string{}
		case tag == "/row":
			if set == nil || row == nil {
				return res, errors.New("malformed output")
			}
			if len(set.Rows) >= protocol.MaxDBRows || data >= protocol.MaxDBResultData {
				set.Truncated = true
				if data >= protocol.MaxDBResultData {
					res.Truncated = true
				}
			} else {
				set.Rows = append(set.Rows, row)
			}
			row = nil
		case strings.HasPrefix(tag, "field"):
			if set == nil || row == nil {
				return res, errors.New("malformed output")
			}
			if len(set.Rows) == 0 && len(row) == len(set.Columns) {
				set.Columns = append(set.Columns, xmlAttr(tag, "name"))
			}
			if strings.HasSuffix(tag, "/") {
				if strings.Contains(tag, `xsi:nil="true"`) {
					row = append(row, nil)
				} else {
					empty := ""
					row = append(row, &empty)
				}
				continue
			}
			// The escaped text is at most 6 bytes per character.
			raw, cut, err := readUntil(br, '<', 6*protocol.MaxDBCell)
			if err != nil {
				return res, err
			}
			if end, _, err := readUntil(br, '>', 16); err != nil || string(end) != "/field" {
				return res, errors.New("malformed output")
			}
			v := xmlUnescape(string(raw))
			if len(v) > protocol.MaxDBCell {
				v, cut = v[:protocol.MaxDBCell], true
			}
			if cut {
				v = strings.ToValidUTF8(v, "") // a character may be cut in two
				set.Clipped = append(set.Clipped, [2]int{len(set.Rows), len(row)})
			}
			data += len(v)
			row = append(row, &v)
		default:
			return res, fmt.Errorf("unexpected <%s>", tag)
		}
	}
}

// readUntil reads up to delim, which it consumes, keeping at most keep
// bytes; clipped says there were more.
func readUntil(br *bufio.Reader, delim byte, keep int) ([]byte, bool, error) {
	var out []byte
	total := 0
	for {
		chunk, err := br.ReadSlice(delim)
		body := chunk
		if err == nil {
			body = chunk[:len(chunk)-1]
		}
		total += len(body)
		if room := keep - len(out); room > 0 {
			out = append(out, body[:min(room, len(body))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, total > keep, err
	}
}

func xmlAttr(tag, name string) string {
	i := strings.Index(tag, " "+name+`="`)
	if i < 0 {
		return ""
	}
	rest := tag[i+len(name)+3:]
	if j := strings.IndexByte(rest, '"'); j >= 0 {
		return xmlUnescape(rest[:j])
	}
	return ""
}

func xmlUnescape(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '&')
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i:]
		j := strings.IndexByte(s, ';')
		if j < 0 || j > 10 {
			b.WriteByte('&')
			s = s[1:]
			continue
		}
		switch ent := s[1:j]; {
		case ent == "lt":
			b.WriteByte('<')
		case ent == "gt":
			b.WriteByte('>')
		case ent == "amp":
			b.WriteByte('&')
		case ent == "quot":
			b.WriteByte('"')
		case ent == "apos":
			b.WriteByte('\'')
		case strings.HasPrefix(ent, "#x"), strings.HasPrefix(ent, "#"):
			base, digits := 10, ent[1:]
			if strings.HasPrefix(ent, "#x") {
				base, digits = 16, ent[2:]
			}
			if n, err := strconv.ParseInt(digits, base, 32); err == nil {
				b.WriteRune(rune(n))
			} else {
				b.WriteString(s[:j+1])
			}
		default:
			b.WriteString(s[:j+1])
		}
		s = s[j+1:]
	}
}
