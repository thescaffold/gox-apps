package table

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

// maxSeparators in one line is more than any table has, and stops one line becoming millions of
// cells before the columns are counted.
const maxSeparators = 20_000

var delimiters = []rune{',', ';', '\t', '|'}

// decodeText is data as UTF-8: by its byte order mark, else UTF-8 when it is valid, else
// Windows-1252, which is what Excel writes for "CSV" on Windows.
func decodeText(data []byte) ([]byte, string, error) {
	from := func(e encoding.Encoding, name string) ([]byte, string, error) {
		out, err := e.NewDecoder().Bytes(data)
		return out, name, err
	}
	var out []byte
	name := "UTF-8"
	var err error
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		out = data[3:]
		if !utf8.Valid(out) {
			return nil, "", &Error{Code: Unreadable, Message: "the file says it is UTF-8 but has characters that are not; save it again as CSV UTF-8"}
		}
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		out, name, err = from(unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM), "UTF-16")
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		out, name, err = from(unicode.UTF16(unicode.BigEndian, unicode.ExpectBOM), "UTF-16")
	case utf8.Valid(data):
		out = data
	default:
		out, name, err = from(charmap.Windows1252, "Windows-1252")
	}
	if err != nil || bytes.IndexByte(out, 0) >= 0 {
		return nil, "", &Error{Code: Unsupported, Message: "this is not a CSV or Excel file"}
	}
	return out, name, nil
}

func reader(text []byte, delim rune) *csv.Reader {
	r := csv.NewReader(bytes.NewReader(text))
	r.Comma = delim
	r.FieldsPerRecord = -1
	return r
}

// delimiterOf is the separator under which the first rows look most like a table: many columns,
// the same number in each row.
func delimiterOf(text []byte) rune {
	best, bestScore := ',', 0
	for _, d := range delimiters {
		r := reader(text, d)
		r.LazyQuotes = true
		width, score := 0, 0
		for i := 0; i < 20; i++ {
			rec, err := r.Read()
			if err != nil {
				break
			}
			if width == 0 {
				width = len(rec)
			}
			if len(rec) == width {
				score += width - 1
			}
		}
		if score > bestScore {
			best, bestScore = d, score
		}
	}
	return best
}

func readCSV(data []byte, l Limits) (*Sheet, error) {
	text, encodingName, err := decodeText(data)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(text, '\n') < 0 { // lines ended as old Macs did, which Excel still offers
		text = bytes.ReplaceAll(text, []byte("\r"), []byte("\n"))
	}
	above := 0
	var delim rune
	// "sep=;" on the first line is Excel's own way to name the separator.
	if first, rest, ok := bytes.Cut(text, []byte("\n")); ok {
		if v := strings.TrimRight(string(first), "\r"); len(v) == 5 && strings.EqualFold(v[:4], "sep=") {
			delim, text, above = rune(v[4]), rest, 1
			if delim == '"' || delim == '\r' || delim == '\n' {
				delim = 0
			}
		}
	}
	for rest := text; len(rest) > 0; {
		line, next, _ := bytes.Cut(rest, []byte("\n"))
		rest = next
		for _, d := range delimiters {
			if bytes.Count(line, []byte(string(d))) > maxSeparators {
				return nil, &Error{Code: TooManyCols, Message: "a line of the file has too many columns"}
			}
		}
	}
	if delim == 0 {
		delim = delimiterOf(text)
	}
	c := &collector{s: &Sheet{Format: CSV, Encoding: encodingName, Delimiter: string(delim)}, l: l}
	r := reader(text, delim)
	inCells := 0 // line breaks inside cells so far: a spreadsheet does not count them as rows
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return c.done()
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				return nil, &Error{Code: BadQuotes, Row: max(pe.Line-inCells+above, 1),
					Message: "a quotation mark (\") here is not closed or is in the middle of a cell; save the file again from your spreadsheet"}
			}
			return nil, &Error{Code: Unreadable, Message: "the file could not be read"}
		}
		line, _ := r.FieldPos(0)
		number := line - inCells + above
		for i, v := range rec {
			inCells += strings.Count(v, "\n")
			rec[i] = Unguard(v)
		}
		if err := c.add(number, rec); err != nil {
			return nil, err
		}
	}
}

// A cell that starts with one of these is run as a formula by spreadsheets when the file is
// opened, and one can send what is beside it elsewhere (CSV injection). The wide forms count too.
const formulaStart = "=+-@\t\r\n＝＋－＠"

func startsFormula(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return s != "" && strings.ContainsRune(formulaStart, r)
}

// guard puts an apostrophe before s when it starts like a formula.
func guard(s string) string {
	if startsFormula(strings.TrimLeft(s, "' \u00a0")) || startsFormula(s) {
		return "'" + s
	}
	return s
}

func unguard(s string) string {
	if strings.HasPrefix(s, "'") && guard(s[1:]) == s {
		return s[1:]
	}
	return s
}

// inParts does f to each part of s that could become a cell of its own: a spreadsheet set to
// another separator than the comma cuts cells there, whatever quotes the file has.
func inParts(s string, f func(string) string) string {
	const cuts = ";\t\r\n|"
	if !strings.ContainsAny(s, cuts) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.IndexAny(s, cuts)
		if i < 0 {
			b.WriteString(f(s))
			return b.String()
		}
		b.WriteString(f(s[:i]))
		b.WriteByte(s[i])
		s = s[i+1:]
	}
}

// Guard is s as a CSV cell no spreadsheet runs as a formula: an apostrophe goes before it when it
// starts like one, and before any part of it that does after a semicolon, a tab, a bar or a new
// line. Unguard gives s back.
func Guard(s string) string { return guard(inParts(s, guard)) }

// Unguard undoes Guard, so a file written with WriteCSV reads back as it was.
func Unguard(s string) string { return inParts(unguard(s), unguard) }

// WriteCSV writes rows as CSV for a spreadsheet: UTF-8 with the mark that makes Excel read accents
// right, and every cell guarded (Guard).
func WriteCSV(w io.Writer, rows [][]string) error {
	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	for _, row := range rows {
		safe := make([]string, len(row))
		for i, v := range row {
			safe[i] = Guard(v)
		}
		if err := cw.Write(safe); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
