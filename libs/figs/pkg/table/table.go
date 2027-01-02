// Package table reads the CSV and Excel files people upload, as one header and rows of text, and
// writes CSV that is safe to open in a spreadsheet.
//
// The file is not trusted. Read bounds the bytes, the bytes once unzipped, the rows, the columns
// and the length of a cell, and the time and memory it spends; it runs no formula and no macro, follows no link, and writes nothing
// to disk.
package table

import (
	"bytes"
	"fmt"
	"strings"
	"time"
)

// Formats of a Sheet.
const (
	CSV  = "csv"
	XLSX = "xlsx"
)

// Limits bound what Read accepts. A zero field takes the value of DefaultLimits.
type Limits struct {
	Bytes    int   // the file as uploaded
	Unzipped int64 // an Excel file once unzipped
	Rows     int   // rows with something in them, besides the header
	Columns  int
	Cell     int // characters in one cell
	// Time is how long reading an Excel file may take. A small one can be made to take hours.
	Time time.Duration
}

// DefaultLimits suit a list someone keeps by hand.
var DefaultLimits = Limits{Bytes: 5 << 20, Unzipped: 50 << 20, Rows: 5000, Columns: 100, Cell: 2000, Time: 10 * time.Second}

func (l Limits) orDefault() Limits {
	d := DefaultLimits
	if l.Bytes <= 0 {
		l.Bytes = d.Bytes
	}
	if l.Unzipped <= 0 {
		l.Unzipped = d.Unzipped
	}
	if l.Rows <= 0 {
		l.Rows = d.Rows
	}
	if l.Columns <= 0 {
		l.Columns = d.Columns
	}
	if l.Cell <= 0 {
		l.Cell = d.Cell
	}
	if l.Time <= 0 {
		l.Time = d.Time
	}
	return l
}

// Codes of an Error.
const (
	Empty       = "empty"
	TooLarge    = "too_large"
	TooManyRows = "too_many_rows"
	TooManyCols = "too_many_columns"
	CellTooLong = "cell_too_long"
	BadQuotes   = "bad_quotes"
	Unreadable  = "unreadable"
	Unsupported = "unsupported"
)

// Error is why a file was refused, in words for the person who chose it.
type Error struct {
	Code    string
	Message string
	// Row is where, as the spreadsheet numbers it; 0 when it is about the whole file.
	Row int
}

func (e *Error) Error() string {
	if e.Row > 0 {
		return fmt.Sprintf("row %d: %s", e.Row, e.Message)
	}
	return e.Message
}

// Row is one row under the header. Number is the row's number in a spreadsheet, the header's
// being 1 when nothing is above it. Cells may be fewer or more than the header's.
type Row struct {
	Number int
	Cells  []string
}

// Sheet is a file's table: its first row with something in it is the header. Rows with nothing in
// them are left out.
type Sheet struct {
	Format string
	// Encoding and Delimiter are how a CSV file was read.
	Encoding  string
	Delimiter string
	// Name is the sheet an Excel file was read from, and Others the visible ones that were not.
	Name   string
	Others []string
	Header []string
	Rows   []Row
}

var (
	zipMagic = []byte("PK\x03\x04")
	oleMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
)

// Read reads a CSV or Excel (.xlsx, .xlsm) file, told apart by its content and not its name. Every
// refusal is an *Error.
//
// Cells are text as the spreadsheet shows them: a number keeps the zeros its format adds, and a
// short date is YYYY-MM-DD. A formula is its last saved result.
func Read(data []byte, l Limits) (*Sheet, error) {
	l = l.orDefault()
	switch {
	case len(data) > l.Bytes:
		return nil, &Error{Code: TooLarge, Message: fmt.Sprintf("the file is larger than %s", size(int64(l.Bytes)))}
	case bytes.HasPrefix(data, oleMagic):
		return nil, &Error{Code: Unsupported, Message: "this is an old Excel file (.xls) or has a password; save it as .xlsx or CSV, without a password"}
	case bytes.HasPrefix(data, zipMagic):
		return readXLSX(data, l)
	}
	return readCSV(data, l)
}

// collector builds a Sheet row by row within the limits.
type collector struct {
	s *Sheet
	l Limits
}

func (c *collector) add(number int, cells []string) error {
	end := len(cells)
	for end > 0 && strings.TrimSpace(cells[end-1]) == "" {
		end--
	}
	if end == 0 {
		return nil
	}
	cells = cells[:end]
	if len(cells) > c.l.Columns {
		return &Error{Code: TooManyCols, Row: number, Message: fmt.Sprintf("there are more than %d columns", c.l.Columns)}
	}
	for _, v := range cells {
		if len(v) > c.l.Cell && len([]rune(v)) > c.l.Cell {
			return &Error{Code: CellTooLong, Row: number, Message: fmt.Sprintf("a cell has more than %d characters", c.l.Cell)}
		}
	}
	if c.s.Header == nil {
		c.s.Header = append([]string(nil), cells...)
		return nil
	}
	if len(c.s.Rows) == c.l.Rows {
		return &Error{Code: TooManyRows, Message: fmt.Sprintf("the file has more than %d rows; split it into smaller files", c.l.Rows)}
	}
	c.s.Rows = append(c.s.Rows, Row{Number: number, Cells: append([]string(nil), cells...)})
	return nil
}

func (c *collector) done() (*Sheet, error) {
	if c.s.Header == nil {
		return nil, &Error{Code: Empty, Message: "the file is empty"}
	}
	return c.s, nil
}

func size(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}
