package table

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func TestCSVFormsRead(t *testing.T) {
	want := &Sheet{Format: CSV, Header: []string{"id", "name", "note"}, Rows: []Row{
		{Number: 2, Cells: []string{"007", "Adébáyọ̀ Ṣọlá", "a, b; c"}},
		{Number: 4, Cells: []string{"008", "Zoë", "two\nlines"}},
		{Number: 5, Cells: []string{"009", "Ngozi"}},
	}}
	with := func(d string) string {
		return strings.ReplaceAll("id|name|note\r\n007|Adébáyọ̀ Ṣọlá|\"a, b; c\"\r\n||\r\n008|Zoë|\"two\nlines\"\r\n009|Ngozi|\r\n", "|", d)
	}
	utf16, _ := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().String(with("\t"))
	for name, c := range map[string]struct{ in, encoding, delim string }{
		"commas":           {with(","), "UTF-8", ","},
		"BOM":              {"\ufeff" + with(","), "UTF-8", ","},
		"semicolons":       {with(";"), "UTF-8", ";"},
		"tabs, UTF-16":     {utf16, "UTF-16", "\t"},
		"Unix line breaks": {strings.ReplaceAll(with(","), "\r", ""), "UTF-8", ","},
	} {
		s, err := Read([]byte(c.in), Limits{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want.Encoding, want.Delimiter = c.encoding, c.delim
		if !reflect.DeepEqual(s, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, s, want)
		}
	}

	latin, _ := charmap.Windows1252.NewEncoder().String("id;name\n1;Zoë Müller\n2;Chloé – “C”\n")
	s, err := Read([]byte(latin), Limits{})
	if err != nil || s.Encoding != "Windows-1252" || s.Rows[0].Cells[1] != "Zoë Müller" || s.Rows[1].Cells[1] != "Chloé – “C”" {
		t.Errorf("Windows-1252: %+v %v", s, err)
	}
	s, err = Read([]byte("sep=|\nid|name\n1|A,B\n"), Limits{})
	if err != nil || s.Delimiter != "|" || s.Rows[0].Number != 3 || s.Rows[0].Cells[1] != "A,B" {
		t.Errorf("sep=: %+v %v", s, err)
	}
	s, err = Read([]byte("name\nA\nB\n"), Limits{})
	if err != nil || len(s.Rows) != 2 {
		t.Errorf("one column: %+v %v", s, err)
	}
}

func TestCSVRefused(t *testing.T) {
	for name, c := range map[string]struct {
		in, code string
		row      int
	}{
		"nothing":           {"", Empty, 0},
		"only blanks":       {"\n , ,\n\n", Empty, 0},
		"a picture":         {"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", Unsupported, 0},
		"an old Excel file": {string(oleMagic) + "...", Unsupported, 0},
		"an open quote":     {"id,name\n1,a\n2,\"b\n3,c\n", BadQuotes, 0},
		"a stray quote":     {"id,name\n1,a\n2,b\"c\n", BadQuotes, 3},
		"too many rows":     {"id\n1\n2\n3\n4\n", TooManyRows, 0},
		"too many columns":  {"a,b,c,d,e,f\n", TooManyCols, 1},
		"a huge line":       {"a\n" + strings.Repeat(",", maxSeparators+1), TooManyCols, 0},
		"a long cell":       {"id\n1\n" + strings.Repeat("é", 21) + "\n", CellTooLong, 3},
		"too large":         {strings.Repeat("x\n", 60_000), TooLarge, 0},
		"half a character":  {"\xef\xbb\xbfid\n\xff\n", Unreadable, 0},
	} {
		_, err := Read([]byte(c.in), Limits{Bytes: 100_000, Rows: 3, Columns: 5, Cell: 20})
		var e *Error
		if !errors.As(err, &e) || e.Code != c.code || (c.row > 0 && e.Row != c.row) {
			t.Errorf("%s: %v (%s), want %s at row %d", name, err, code(err), c.code, c.row)
		}
	}
}

func book(t *testing.T, fill func(f *excelize.File)) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	fill(f)
	b, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestExcelRead(t *testing.T) {
	set := func(f *excelize.File, sheet, cell string, v any) {
		if err := f.SetCellValue(sheet, cell, v); err != nil {
			t.Fatal(err)
		}
	}
	data := book(t, func(f *excelize.File) {
		style := func(s excelize.Style) int {
			id, err := f.NewStyle(&s)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		_ = f.SetSheetName("Sheet1", "Hidden")
		_, _ = f.NewSheet("Students")
		_, _ = f.NewSheet("Notes")
		set(f, "Hidden", "A1", "secret")
		f.SetActiveSheet(1)
		_ = f.SetSheetVisible("Hidden", false)
		zeros := "00000"
		for i, v := range []any{"id", "born", "phone", "sum"} {
			c, _ := excelize.CoordinatesToCellName(i+1, 2)
			set(f, "Students", c, v)
		}
		set(f, "Students", "A3", 42)
		_ = f.SetCellStyle("Students", "A3", "A3", style(excelize.Style{CustomNumFmt: &zeros}))
		set(f, "Students", "B3", 40251)
		_ = f.SetCellStyle("Students", "B3", "B3", style(excelize.Style{NumFmt: 14}))
		set(f, "Students", "C3", 2348035550142)
		_ = f.SetCellFormula("Students", "D3", `HYPERLINK("http://example.test/","x")`)
		set(f, "Students", "A900", "far")
	})
	s, err := Read(data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	want := &Sheet{Format: XLSX, Name: "Students", Others: []string{"Notes"}, Header: []string{"id", "born", "phone", "sum"}, Rows: []Row{
		{Number: 3, Cells: []string{"00042", "2010-03-14", "2348035550142"}}, {Number: 900, Cells: []string{"far"}}}}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("got %+v\nwant %+v", s, want)
	}
}

// part is a file inside a hand-made Excel file.
type part struct{ name, body string }

func zipped(parts ...part) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, p := range parts {
		f, _ := w.Create(p.name)
		_, _ = f.Write([]byte(p.body))
	}
	w.Close()
	return b.Bytes()
}

func sheetFile(sheet, strs string) []byte {
	return zipped(
		part{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`},
		part{"_rels/.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		part{"xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" sheetId="1" r:id="r1"/></sheets></workbook>`},
		part{"xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`},
		part{"xl/worksheets/sheet1.xml", sheet}, part{"xl/sharedStrings.xml", strs})
}

func TestHostileExcel(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	const open, shut = `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`, `</sheetData></worksheet>`
	good := open + `<row r="1"><c r="A1" t="inlineStr"><is><t>id</t></is></c></row><row r="2"><c r="A2" t="inlineStr"><is><t>1</t></is></c></row>` + shut
	noStrings := `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"/>`
	if s, err := Read(sheetFile(good, noStrings), Limits{}); err != nil || len(s.Rows) != 1 {
		t.Fatalf("the hand-made file itself: %+v %v", s, err)
	}
	if s, err := Read(sheetFile(open+`<row r="1"><c r="A1"><v>1</v></c></row><row r="1048576"><c r="A1048576"><v>2</v></c></row>`+shut, noStrings), Limits{}); err != nil || len(s.Rows) != 1 || s.Rows[0].Number != 1048576 {
		t.Errorf("a row far below: %+v %v", s, err)
	}
	stored := func() []byte { // a stored entry with an encrypted file's mark in it
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		f, _ := w.CreateHeader(&zip.FileHeader{Name: "xl/embeddings/x.bin", Method: zip.Store})
		_, _ = f.Write(oleMagic)
		w.Close()
		return b.Bytes()
	}()
	many := func() []byte {
		p := []part{{"xl/workbook.xml", ""}}
		for i := 0; i <= maxParts; i++ {
			p = append(p, part{fmt.Sprintf("x/%d", i), ""})
		}
		return zipped(p...)
	}()
	liar := sheetFile(good, noStrings) // the central directory says a part is smaller than it is
	if i := bytes.LastIndex(liar, []byte("xl/worksheets/sheet1.xml")); i > 0 {
		copy(liar[i-46+24:], []byte{5, 0, 0, 0})
	}
	for name, c := range map[string]struct {
		in   []byte
		code string
	}{
		"a zip bomb":                   {sheetFile(open+strings.Repeat(" ", 60<<20)+shut, noStrings), TooLarge},
		"a bomb in the texts":          {sheetFile(good, "<sst>"+strings.Repeat("<si><t/></si>", 1_100_000)+"</sst>"), TooLarge},
		"a bomb in the styles":         {zipped(part{"xl/workbook.xml", ""}, part{"xl/styles.xml", strings.Repeat(" ", maxPart+1)}), TooLarge},
		"entities":                     {sheetFile(`<!DOCTYPE x [<!ENTITY a "aaaa"><!ENTITY b "&a;&a;&a;">]>`+open+`<row r="1"><c r="A1" t="inlineStr"><is><t>&b;</t></is></c></row>`+shut, noStrings), ""},
		"a cell at the far right":      {sheetFile(open+`<row r="1"><c r="XFD1"><v>1</v></c></row>`+shut, noStrings), TooManyCols},
		"a column past the end":        {sheetFile(open+`<row r="1"><c r="ZZZZZZZ1"><v>1</v></c></row>`+shut, noStrings), Unreadable},
		"a text that is not there":     {sheetFile(open+`<row r="1"><c r="A1" t="s"><v>-5</v></c></row><row r="2"><c r="A2" t="s"><v>99999999999</v></c></row>`+shut, noStrings), ""},
		"too many rows":                {sheetFile(open+strings.Repeat(`<row><c><v>1</v></c></row>`, 5002)+shut, noStrings), TooManyRows},
		"blank cells at the far right": {sheetFile(open+strings.Repeat(`<row><c r="XFD1" t="inlineStr"><is><t> </t></is></c></row>`, 100_000)+shut, noStrings), TooLarge},
		"one long text many times":     {sheetFile(open+`<row>`+strings.Repeat(`<c t="s"><v>0</v></c>`, 16_000)+`</row>`+shut, `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>`+strings.Repeat("a", 100_000)+"</t></si></sst>"), TooLarge},
		"a text no cell can have":      {sheetFile(open+`<row><c t="s"><v>0</v></c></row>`+shut, "<sst><si><r><t>"+strings.Repeat("a", 100_000)+"</t></r><r><t>"+strings.Repeat("a", 100_000)+"</t></r></si></sst>"), Unreadable},
		"a long blank many times":      {sheetFile(open+strings.Repeat(`<row><c t="s"><v>0</v></c></row>`, 100_000)+shut, `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t xml:space="preserve">`+strings.Repeat(" ", 30_000)+"</t></si></sst>"), TooLarge},
		"an endless number format":     {zipped(part{"xl/workbook.xml", ""}, part{"xl/styles.xml", `<styleSheet><numFmts><numFmt numFmtId="200" formatCode="` + strings.Repeat("0", 5000) + `"/></numFmts></styleSheet>`}), Unreadable},
		"a million blank rows":         {sheetFile(open+strings.Repeat(`<row><c s="1"/></row>`, 1_000_000)+shut, noStrings), Empty},
		"an encrypted part":            {stored, Unsupported},
		"too many parts":               {many, Unreadable},
		"not a workbook":               {zipped(part{"word/document.xml", "<w/>"}), Unsupported},
		"half a file":                  {sheetFile(good, noStrings)[:300], Unreadable},
		"a row past the end":           {sheetFile(open+`<row r="1"><c r="A1"><v>1</v></c></row><row r="9000000000000000000"/>`+shut, noStrings), Unreadable},
		"no sheets":                    {zipped(part{"xl/workbook.xml", "<workbook/>"}), Unreadable},
		"a size that lies":             {liar, Empty},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		s, err := Read(c.in, Limits{})
		runtime.ReadMemStats(&after)
		if c.code == "" {
			if err != nil && code(err) != Unreadable && code(err) != Empty {
				t.Errorf("%s: %v", name, err)
			}
		} else if code(err) != c.code {
			t.Errorf("%s: %+v %v (%s), want %s", name, s, err, code(err), c.code)
		}
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 1500 {
			t.Errorf("%s: %d MB allocated", name, used)
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) > 0 {
		t.Errorf("%d temporary files left", len(left))
	}
}

func TestWriteCSVIsSafeAndReadsBack(t *testing.T) {
	rows := [][]string{
		{"id", "name"},
		{"=1+1", "+2348035550142"}, {"-5", "@SUM(A1)"}, {"\t=x", " =HYPERLINK(\"http://example.test\")"},
		{"x;=1+1", "a; +b|@c"}, {"'x;'=1", "a\n=1\n\t-2"}, {"'=already", "it's"}, {"＝1", "Adébáyọ̀, \"Ṣọlá\""}, {"'quoted", "a\nb"},
	}
	var b bytes.Buffer
	if err := WriteCSV(&b, rows); err != nil {
		t.Fatal(err)
	}
	raw, err := csv.NewReader(bytes.NewReader(b.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range raw {
		for _, v := range r {
			for _, x := range strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(";|\t\n", r) }) {
				if startsFormula(strings.TrimSpace(x)) {
					t.Errorf("%q would run", v)
				}
			}
		}
	}
	s, err := Read(b.Bytes(), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range s.Rows {
		if !reflect.DeepEqual(r.Cells, rows[i+1]) {
			t.Errorf("row %d: %q, wrote %q", i, r.Cells, rows[i+1])
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add([]byte("id,name\n1,\"a\n b\"\n"))
	f.Add([]byte("sep=;\nid;name\n1;2\n"))
	f.Add([]byte("\xff\xfei\x00d\x00"))
	f.Add(sheetFile(`<worksheet><sheetData><row r="1"><c r="A1"><v>1</v></c></row></sheetData></worksheet>`, "<sst/>"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var s *Sheet
		var err error
		read := make(chan struct{})
		go func() { defer close(read); s, err = Read(data, Limits{}) }()
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			t.Fatal("still reading after 5 seconds")
		}
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		last := 0
		for _, r := range s.Rows {
			if r.Number <= last {
				t.Fatalf("row numbers go back: %d after %d", r.Number, last)
			}
			last = r.Number
		}
	})
}

func FuzzGuard(f *testing.F) {
	f.Add("=1")
	f.Add("''=1")
	f.Add("a;=1\n'-2")
	f.Fuzz(func(t *testing.T, s string) {
		if g := Guard(s); Unguard(g) != s || startsFormula(g) {
			t.Fatalf("%q guarded as %q reads back %q", s, g, Unguard(g))
		}
	})
}

func TestLinesEndedAsOldMacsDid(t *testing.T) {
	s, err := Read([]byte("id,name\r1,Ada\r2,Obi\r"), Limits{})
	if err != nil || len(s.Rows) != 2 || s.Rows[1].Cells[1] != "Obi" || s.Rows[1].Number != 3 {
		t.Errorf("%+v %v", s, err)
	}
}

func TestReadingHasAnEnd(t *testing.T) {
	file := sheetFile(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`+strings.Repeat(`<row><c><v>1</v></c></row>`, 4000)+`</sheetData></worksheet>`,
		`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"/>`)
	if _, err := Read(file, Limits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file, Limits{Time: time.Nanosecond}); code(err) != TooLarge {
		t.Errorf("%v", err)
	}
}
