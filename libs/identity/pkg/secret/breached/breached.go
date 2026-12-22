// Package breached is an offline list of passwords known from data breaches,
// for identity's strict password rule (IDENTITY_PASSWORD_STRICT). The list is
// embedded (see SOURCE.md for where it comes from and how to refresh it) and
// read on the first check, so a host that never turns the rule on never loads it.
package breached

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"sort"
	"strings"
	"sync"
)

//go:embed breached.txt.gz
var listGz []byte

var (
	once sync.Once
	list []string // sorted byte-wise
)

func load() {
	r, err := gzip.NewReader(bytes.NewReader(listGz))
	if err != nil {
		panic("breached: the embedded list is unreadable: " + err.Error())
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		panic("breached: the embedded list is unreadable: " + err.Error())
	}
	list = strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if !sort.StringsAreSorted(list) {
		sort.Strings(list)
	}
}

// Count is the number of passwords on the list.
func Count() int {
	once.Do(load)
	return len(list)
}

// Contains reports whether p, or p in lower case, is on the list (so changing
// the case of a breached password is no way round it).
func Contains(p string) bool {
	once.Do(load)
	for _, c := range []string{p, strings.ToLower(p)} {
		if i := sort.SearchStrings(list, c); i < len(list) && list[i] == c {
			return true
		}
	}
	return false
}
