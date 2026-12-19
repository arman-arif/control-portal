package protocol

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// The database browser. db.query runs SQL in one database as database root
// and returns its result sets. It is a direct job; the panel builds the SQL
// for browsing and row edits, and passes the SQL box's text as it is.
//
// The agent runs the mysql client with --binary-mode and --local-infile=0,
// so client commands (\! system, source, pager, tee) and LOAD DATA LOCAL,
// which would run as the system root user, are refused.
const ActionDBQuery = "db.query" // params: DBQuery; result: DBQueryResult

const (
	MaxDBQuerySQL   = 256 << 10 // bytes of SQL
	MaxDBRows       = 1000      // rows per result set
	MaxDBCell       = 16 << 10  // bytes of one value; longer ones are cut
	MaxDBResultData = 512 << 10 // bytes of values over all result sets
	DBQueryTimeout  = 30        // seconds a statement may run
)

type DBQuery struct {
	Database string `json:"database"`
	SQL      string `json:"sql"`
}

func (q DBQuery) Validate() error {
	if err := ValidateDBName(q.Database); err != nil {
		return err
	}
	if q.SQL == "" || len(q.SQL) > MaxDBQuerySQL {
		return fmt.Errorf("the SQL must be 1 to %d bytes", MaxDBQuerySQL)
	}
	if !utf8.ValidString(q.SQL) {
		return errors.New("the SQL must be UTF-8 text")
	}
	return nil
}

// DBResultSet is one statement's result. A nil value is NULL. Values of
// binary columns come as 0x… hex. Clipped lists [row, column] of values cut
// at MaxDBCell bytes.
type DBResultSet struct {
	Statement string      `json:"statement"`
	Columns   []string    `json:"columns"`
	Rows      [][]*string `json:"rows"`
	Clipped   [][2]int    `json:"clipped,omitempty"`
	Truncated bool        `json:"truncated,omitempty"` // more rows than were returned
}

// DBQueryResult holds the result sets of the statements that returned
// rows, in order. Statements run until one fails; Error is its message.
type DBQueryResult struct {
	Sets      []DBResultSet `json:"sets"`
	Error     string        `json:"error,omitempty"`
	Truncated bool          `json:"truncated,omitempty"` // output stopped at a limit
}
