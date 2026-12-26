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
	"time"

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
	// maxText and maxFormat are the longest cell and number format Excel itself allows, in bytes
	// and with room to spare. A sheet names them by number, and the parser copies them for each cell.
	maxText   = 4 * 32_767
	maxFormat = 4 * 255
	// maxRowText is the most text one row can take, which is held at once.
	maxRowText = 64 << 20
	// maxWork is the cells and text gone through, in bytes, blank ones and those thrown away too: a
	// blank cell in the last column makes 16,384 of a row, and costs the file next to nothing.
	maxWork  = 256 << 20
	cellWork = 16
)

var tooMuch = &Error{Code: TooLarge, Message: "the Excel file takes too long to read; copy the list alone into a new file, or save it as CSV"}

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
	workbook, longest := false, 0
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
			var err error
			if longest, err = countStrings(f, tooLarge); err != nil {
				return err
			}
		}
		if name == "xl/styles.xml" {
			if err := checkFormats(f); err != nil {
				return err
			}
		}
	}
	const lastColumn = 16_384
	if longest*lastColumn > maxRowText {
		// Any part may be a sheet, whatever its name says.
		for _, f := range zr.File {
			if err := checkRows(f, longest); err != nil {
				return err
			}
		}
	}
	if !workbook {
		return &Error{Code: Unsupported, Message: "this is not a CSV or Excel file"}
	}
	return nil
}

// eachToken gives do the XML tokens of f until the end, an error of do, or something that is not
// XML, which it answers as notExcel.
func eachToken(f *zip.File, do func(xml.Token) error) error {
	r, err := f.Open()
	if err != nil {
		return notExcel
	}
	defer r.Close()
	d := xml.NewDecoder(r)
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return notExcel
		}
		if err := do(t); err != nil {
			return err
		}
	}
}

// countStrings bounds the shared texts and says how long the longest is, in bytes.
func countStrings(f *zip.File, tooLarge error) (longest int, err error) {
	n, long := 0, 0
	err = eachToken(f, func(t xml.Token) error {
		switch t := t.(type) {
		case xml.StartElement:
			// Every element counts: rich text and phonetic runs are kept in memory like the texts.
			if n++; n > 4*maxStrings {
				return tooLarge
			}
			if t.Name.Local == "si" {
				long = 0
			}
		case xml.CharData:
			if long += len(t); long > maxText {
				return notExcel
			}
			longest = max(longest, long)
		}
		return nil
	})
	return longest, err
}

func checkFormats(f *zip.File) error {
	return eachToken(f, func(t xml.Token) error {
		if e, ok := t.(xml.StartElement); ok {
			for _, a := range e.Attr {
				if a.Name.Local == "formatCode" && len(a.Value) > maxFormat {
					return notExcel
				}
			}
		}
		return nil
	})
}

// checkRows refuses a sheet with a row of so many cells that, were each the longest shared text,
// it would not fit in memory.
func checkRows(f *zip.File, longest int) error {
	cells := 0
	err := eachToken(f, func(t xml.Token) error {
		if e, ok := t.(xml.StartElement); ok {
			switch e.Name.Local {
			case "row":
				cells = 0
			case "c":
				if cells++; cells*longest > maxRowText {
					return tooMuch
				}
			}
		}
		return nil
	})
	if err == notExcel { // a picture, say; if it is a sheet the parser stops there too
		return nil
	}
	return err
}

func readXLSX(data []byte, l Limits) (s *Sheet, err error) {
	// The parser decrypts any file with this mark in it, at a cost the file itself sets.
	if bytes.Contains(data, oleMagic) {
		return nil, &Error{Code: Unsupported, Message: "the Excel file has another file or a password in it; save it as CSV"}
	}
	end := time.Now().Add(l.Time)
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
	work := 0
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
			work += len(cells) * cellWork
			for _, v := range cells {
				work += len(v)
			}
			if work > maxWork || time.Now().After(end) {
				rows.Close()
				return nil, tooMuch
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
