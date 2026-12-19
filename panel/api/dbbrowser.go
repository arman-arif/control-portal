package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// The database browser runs db.query jobs as database root, in one database
// Keel manages. The panel builds the SQL for tables, rows and row edits:
// names are quoted with backticks, values sent as hex literals, so nothing
// typed by a user is ever spliced into SQL as it is. The SQL box sends its
// text unchanged.
//
// The job history records what was changed (table, operation), never row
// values or SQL text, which can hold secrets.

const dbPageSize = 100

func sqlIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// sqlText is a utf8mb4 string literal of s, whatever it contains.
func sqlText(s string) string {
	return "CONVERT(X'" + hex.EncodeToString([]byte(s)) + "' USING utf8mb4)"
}

type dbColumn struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"` // as declared, such as varchar(255)
	Nullable bool    `json:"nullable"`
	Key      string  `json:"key"` // PRI, UNI, MUL or empty
	Default  *string `json:"default"`
	Extra    string  `json:"extra"`
	Binary   bool    `json:"binary"`   // values are 0x… hex
	Editable bool    `json:"editable"` // not generated, not spatial
}

var (
	binaryTypes  = []string{"binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob", "bit"}
	spatialTypes = []string{"geometry", "point", "linestring", "polygon", "multipoint", "multilinestring", "multipolygon", "geometrycollection"}
	hexValue     = regexp.MustCompile(`^(0x([0-9A-Fa-f]{2})*)?$`)
)

// browsableDatabase loads a database from the path that is ready to browse.
func (a *API) browsableDatabase(w http.ResponseWriter, r *http.Request) (store.Database, bool) {
	db, ok := a.databaseFromPath(w, r)
	if ok && db.Status != store.DBActive {
		writeError(w, http.StatusConflict, "the database is "+db.Status+"; it can be browsed once it is active")
		return db, false
	}
	return db, ok
}

// runQuery runs SQL in db. A failed statement comes back in res.Error.
func (a *API) runQuery(ctx context.Context, db store.Database, sql string) (protocol.DBQueryResult, error) {
	var res protocol.DBQueryResult
	q := protocol.DBQuery{Database: db.Name, SQL: sql}
	if err := q.Validate(); err != nil {
		return res, &apiError{http.StatusBadRequest, err.Error()}
	}
	jr, err := a.runToolJob(ctx, db.ServerID, protocol.Job{Action: protocol.ActionDBQuery, Params: mustJSON(q)})
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal(jr.Result, &res); err != nil {
		return res, err
	}
	return res, nil
}

// runPanelQuery runs SQL the panel built, where a failed statement is an
// error and each statement must return a result set.
func (a *API) runPanelQuery(ctx context.Context, db store.Database, sql string, sets int) ([]protocol.DBResultSet, error) {
	res, err := a.runQuery(ctx, db, sql)
	if err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, &apiError{http.StatusUnprocessableEntity, res.Error}
	}
	if len(res.Sets) != sets {
		return nil, &apiError{http.StatusUnprocessableEntity, "the server returned an unexpected result"}
	}
	return res.Sets, nil
}

func cell(row []*string, i int) string {
	if i < len(row) && row[i] != nil {
		return *row[i]
	}
	return ""
}

func (a *API) handleListTables(w http.ResponseWriter, r *http.Request) {
	db, ok := a.browsableDatabase(w, r)
	if !ok {
		return
	}
	sets, err := a.runPanelQuery(r.Context(), db, "SELECT TABLE_NAME, TABLE_TYPE, ENGINE, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH "+
		"FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME", 1)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	type table struct {
		Name   string `json:"name"`
		View   bool   `json:"view"`
		Engine string `json:"engine"`
		Rows   int64  `json:"rows"` // an estimate for InnoDB
		Size   int64  `json:"size"`
	}
	tables := []table{}
	for _, row := range sets[0].Rows {
		rows, _ := strconv.ParseInt(cell(row, 3), 10, 64)
		size, _ := strconv.ParseInt(cell(row, 4), 10, 64)
		tables = append(tables, table{Name: cell(row, 0), View: cell(row, 1) == "VIEW", Engine: cell(row, 2), Rows: rows, Size: size})
	}
	writeJSON(w, http.StatusOK, map[string]any{"database": db.Name, "server_id": db.ServerID, "tables": tables, "truncated": sets[0].Truncated})
}

// tableColumns reads a table's columns and primary key; 404 if it doesn't
// exist.
func (a *API) tableColumns(ctx context.Context, db store.Database, table string) ([]dbColumn, []string, error) {
	sets, err := a.runPanelQuery(ctx, db, "SELECT COLUMN_NAME, COLUMN_TYPE, DATA_TYPE, IS_NULLABLE, COLUMN_KEY, COLUMN_DEFAULT, EXTRA "+
		"FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = "+sqlText(table)+" ORDER BY ORDINAL_POSITION;\n"+
		"SELECT COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = "+sqlText(table)+
		" AND CONSTRAINT_NAME = 'PRIMARY' ORDER BY ORDINAL_POSITION", 2)
	if err != nil {
		return nil, nil, err
	}
	if len(sets[0].Rows) == 0 {
		return nil, nil, &apiError{http.StatusNotFound, "table not found"}
	}
	cols := make([]dbColumn, 0, len(sets[0].Rows))
	for _, row := range sets[0].Rows {
		dataType := strings.ToLower(cell(row, 2))
		extra := cell(row, 6)
		c := dbColumn{Name: cell(row, 0), Type: cell(row, 1), Nullable: cell(row, 3) == "YES", Key: cell(row, 4), Default: row[5], Extra: extra,
			Binary: slices.Contains(binaryTypes, dataType)}
		c.Editable = !strings.Contains(strings.ToUpper(extra), "GENERATED") && !slices.Contains(spatialTypes, dataType)
		cols = append(cols, c)
	}
	var pk []string
	for _, row := range sets[1].Rows {
		pk = append(pk, cell(row, 0))
	}
	return cols, pk, nil
}

func (a *API) handleTableRows(w http.ResponseWriter, r *http.Request) {
	db, ok := a.browsableDatabase(w, r)
	if !ok {
		return
	}
	table := r.PathValue("table")
	cols, pk, err := a.tableColumns(r.Context(), db, table)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	offset = max(offset, 0)
	order := pk
	if o := q.Get("order"); o != "" {
		if !slices.ContainsFunc(cols, func(c dbColumn) bool { return c.Name == o }) {
			writeError(w, http.StatusBadRequest, "no such column to sort by")
			return
		}
		order = []string{o}
	}
	sql := "SELECT * FROM " + sqlIdent(table)
	if len(order) > 0 {
		dir := ""
		if q.Get("desc") == "1" {
			dir = " DESC"
		}
		parts := make([]string, len(order))
		for i, c := range order {
			parts[i] = sqlIdent(c) + dir
		}
		sql += " ORDER BY " + strings.Join(parts, ", ")
	}
	sql += fmt.Sprintf(" LIMIT %d OFFSET %d", dbPageSize+1, offset)
	sets, err := a.runPanelQuery(r.Context(), db, sql, 1)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	rows := sets[0].Rows
	more := len(rows) > dbPageSize
	if more {
		rows = rows[:dbPageSize]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"columns": cols, "primary_key": pk, "rows": rows, "clipped": sets[0].Clipped,
		"offset": offset, "page_size": dbPageSize, "more": more || sets[0].Truncated,
	})
}

// valueSQL is the literal for a value typed into a column.
func valueSQL(c dbColumn, v *string) (string, error) {
	if v == nil {
		return "NULL", nil
	}
	if c.Binary {
		if !hexValue.MatchString(*v) {
			return "", fmt.Errorf("%s holds binary data: give it as 0x followed by hex digits", c.Name)
		}
		return "X'" + strings.TrimPrefix(*v, "0x") + "'", nil
	}
	if !utf8.ValidString(*v) {
		return "", fmt.Errorf("%s: the value must be UTF-8 text", c.Name)
	}
	return sqlText(*v), nil
}

type rowChange struct {
	Op     string             `json:"op"`     // insert, update or delete
	Key    map[string]*string `json:"key"`    // primary key values of the row, for update and delete
	Values map[string]*string `json:"values"` // new values, null for NULL
}

// rowChangeSQL builds the statement for a change, followed by a query of
// the rows it affected.
func rowChangeSQL(table string, cols []dbColumn, pk []string, in rowChange) (string, error) {
	byName := map[string]dbColumn{}
	for _, c := range cols {
		byName[c.Name] = c
	}
	var where []string
	if in.Op == "update" || in.Op == "delete" {
		if len(pk) == 0 {
			return "", errors.New("this table has no primary key, so its rows can only be changed with SQL")
		}
		if len(in.Key) != len(pk) {
			return "", errors.New("give the row's whole primary key")
		}
		for _, name := range pk {
			v, ok := in.Key[name]
			if !ok || v == nil {
				return "", errors.New("give the row's whole primary key")
			}
			lit, err := valueSQL(byName[name], v)
			if err != nil {
				return "", err
			}
			where = append(where, sqlIdent(name)+" = "+lit)
		}
	}
	names := make([]string, 0, len(in.Values))
	for name := range in.Values {
		names = append(names, name)
	}
	slices.Sort(names)
	var targets, values []string
	for _, name := range names {
		c, ok := byName[name]
		if !ok {
			return "", fmt.Errorf("there is no column %q", name)
		}
		if !c.Editable {
			return "", fmt.Errorf("%s can't be edited here", name)
		}
		if in.Values[name] == nil && !c.Nullable {
			return "", fmt.Errorf("%s can't be NULL", name)
		}
		lit, err := valueSQL(c, in.Values[name])
		if err != nil {
			return "", err
		}
		targets, values = append(targets, sqlIdent(name)), append(values, lit)
	}
	t := sqlIdent(table)
	var sql string
	switch in.Op {
	case "insert":
		sql = "INSERT INTO " + t + " (" + strings.Join(targets, ", ") + ") VALUES (" + strings.Join(values, ", ") + ")"
	case "update":
		if len(targets) == 0 {
			return "", errors.New("nothing to change")
		}
		set := make([]string, len(targets))
		for i := range targets {
			set[i] = targets[i] + " = " + values[i]
		}
		sql = "UPDATE " + t + " SET " + strings.Join(set, ", ") + " WHERE " + strings.Join(where, " AND ") + " LIMIT 1"
	case "delete":
		sql = "DELETE FROM " + t + " WHERE " + strings.Join(where, " AND ") + " LIMIT 1"
	default:
		return "", errors.New("the operation must be insert, update or delete")
	}
	return sql + ";\nSELECT ROW_COUNT() AS affected", nil
}

func (a *API) handleChangeRow(w http.ResponseWriter, r *http.Request) {
	db, ok := a.browsableDatabase(w, r)
	if !ok {
		return
	}
	var in rowChange
	if !readJSON(w, r, &in) {
		return
	}
	table := r.PathValue("table")
	cols, pk, err := a.tableColumns(r.Context(), db, table)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	sql, err := rowChangeSQL(table, cols, pk, in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sets, err := a.runPanelQuery(r.Context(), db, sql, 1)
	a.recordDBChange(r, db, map[string]any{"database": db.Name, "table": table, "op": in.Op}, err)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	affected, _ := strconv.Atoi(cell(sets[0].Rows[0], 0))
	if affected == 0 && in.Op == "delete" {
		writeError(w, http.StatusNotFound, "the row is gone; reload the table")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"affected": affected})
}

func (a *API) handleRunSQL(w http.ResponseWriter, r *http.Request) {
	db, ok := a.browsableDatabase(w, r)
	if !ok {
		return
	}
	var in struct {
		SQL string `json:"sql"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.SQL) == "" {
		writeError(w, http.StatusBadRequest, "write some SQL to run")
		return
	}
	res, err := a.runQuery(r.Context(), db, in.SQL)
	recorded := err
	if err == nil && res.Error != "" {
		recorded = &apiError{http.StatusUnprocessableEntity, res.Error}
	}
	a.recordDBChange(r, db, map[string]any{"database": db.Name, "op": "sql"}, recorded)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// recordDBChange puts a change in the database's job history. It is
// recorded once it reached the server, failed or not.
func (a *API) recordDBChange(r *http.Request, db store.Database, params map[string]any, err error) {
	if err != nil && !isAgentRefusal(err) {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if rerr := a.store.RecordJob(r.Context(), userFrom(r).ID, db.ServerID, store.DatabaseRef(db.ID), protocol.ActionDBQuery, mustJSON(params), err == nil, msg); rerr != nil {
		log.Printf("recording database change on server %d: %v", db.ServerID, rerr)
	}
}
