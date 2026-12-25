package table

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/xuri/excelize/v2"
)

const (
	// maxParts and maxPart bound the files inside an Excel file: how many, and how large any one
	// is that is not a sheet, the shared text or a picture. Those are parsed whole.
	maxParts = 2000
	maxPart  = 4 << 20
	// maxStrings bounds the shared texts, each of which takes far more memory than it does in the
	// file.
	maxStrings = 500_000
	// maxRow is the last row a sheet can have. The parser counts up to whatever row a file names.
	maxRow = 1 << 20
)

var notExcel = &Error{Code: Unreadable, Message: "the Excel file is damaged or is not one; open it and save it again as .xlsx, or as CSV"}

// checkZip refuses what would cost too much to open. The sizes a zip declares can be trusted here:
// reading an entry that is longer than it says fails.
func checkZip(data []byte, l Limits) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return notExcel
	}
	if len(zr.File) > maxParts {
		return notExcel
	}
	tooLarge := &Error{Code: TooLarge, Message: fmt.Sprintf("the Excel file is larger than %s once opened; save only the sheet you need, or save it as CSV", size(l.Unzipped))}
	var total uint64
	workbook := false
	for _, f := range zr.File {
		if f.UncompressedSize64 > uint64(l.Unzipped) {
			return tooLarge
		}
		if total += f.UncompressedSize64; total > uint64(l.Unzipped) {
			return tooLarge
		}
		name := strings.ToLower(strings.ReplaceAll(f.Name, `\`, "/"))
		workbook = workbook || name == "xl/workbook.xml"
		shared := name == "xl/sharedstrings.xml"
		if ext := path.Ext(name); (ext == ".xml" || ext == ".rels") && !shared && !strings.HasPrefix(name, "xl/worksheets/") && f.UncompressedSize64 > maxPart {
			return tooLarge
		}
		if shared {
			if err := countStrings(f, tooLarge); err != nil {
				return err
			}
		}
	}
	if !workbook {
		return &Error{Code: Unsupported, Message: "this is not a CSV or Excel file"}
	}
	return nil
}

func countStrings(f *zip.File, tooLarge error) error {
	r, err := f.Open()
	if err != nil {
		return notExcel
	}
	defer r.Close()
	d := xml.NewDecoder(r)
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for n := 0; ; {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return notExcel
		}
		// Every element counts: rich text and phonetic runs are kept in memory like the texts.
		if _, ok := t.(xml.StartElement); ok {
			if n++; n > 4*maxStrings {
				return tooLarge
			}
		}
	}
}

func readXLSX(data []byte, l Limits) (s *Sheet, err error) {
	// The parser decrypts any file with this mark in it, at a cost the file itself sets.
	if bytes.Contains(data, oleMagic) {
		return nil, &Error{Code: Unsupported, Message: "the Excel file has another file or a password in it; save it as CSV"}
	}
	if err := checkZip(data, l); err != nil {
		return nil, err
	}
	// The parser is written for files Excel made; a damaged one must not take the process down.
	defer func() {
		if recover() != nil {
			s, err = nil, notExcel
		}
	}()
	f, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{
		UnzipSizeLimit: l.Unzipped, UnzipXMLSizeLimit: l.Unzipped, // nothing is unzipped to disk
		ShortDatePattern: "yyyy-mm-dd",
	})
	if f != nil {
		defer f.Close()
	}
	if err != nil {
		return nil, notExcel
	}
	var visible []string
	for _, name := range f.GetSheetList() {
		if ok, err := f.GetSheetVisible(name); err == nil && ok {
			visible = append(visible, name)
		}
	}
	for i, name := range visible {
		c := &collector{s: &Sheet{Format: XLSX, Name: name, Others: append([]string(nil), visible[i+1:]...)}, l: l}
		rows, err := f.Rows(name)
		if err != nil {
			continue // a chart or a macro sheet
		}
		for n := 1; rows.Next(); n++ {
			if n > maxRow {
				rows.Close()
				return nil, notExcel
			}
			cells, err := rows.Columns()
			if err != nil {
				rows.Close()
				return nil, notExcel
			}
			if err := c.add(n, cells); err != nil {
				rows.Close()
				return nil, err
			}
		}
		err = rows.Error()
		rows.Close()
		if err != nil {
			return nil, notExcel
		}
		if c.s.Header != nil {
			return c.done()
		}
	}
	return nil, &Error{Code: Empty, Message: "the file is empty"}
}
