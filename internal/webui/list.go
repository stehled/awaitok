package webui

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
)

type Filter struct {
	Name, Label, Value string
	Options            []string
}

type List struct {
	Items                []Entry
	Demo, Filtered       bool
	Path, Previous, Next string
	Total, Page, Pages   int
	Filters              []Filter
}

// NewList receives only authorized rows. Never derive filter options from the
// deployment, which can include other users' accounts and action types.
func NewList(path string, query url.Values, rows []Entry) List {
	l := List{Path: path}
	params := url.Values{}
	for i, key := range []string{"type", "account", "status"} {
		f := Filter{Name: key, Label: []string{"Action type", "Account", "Status"}[i], Value: query.Get(key)}
		options := map[string]bool{}
		for _, row := range rows {
			options[row.filters()[i]] = true
		}
		f.Options = slices.Sorted(maps.Keys(options))
		if f.Value != "" {
			params.Set(key, f.Value)
			l.Filtered = true
		}
		l.Filters = append(l.Filters, f)
	}
	for _, row := range rows {
		match := true
		for i, value := range row.filters() {
			if want := l.Filters[i].Value; want != "" && want != value {
				match = false
				break
			}
		}
		if match {
			l.Items = append(l.Items, row)
		}
	}
	const size = 25
	l.Total = len(l.Items)
	l.Pages = max(1, (l.Total+size-1)/size)
	n, _ := strconv.Atoi(query.Get("page"))
	l.Page = min(max(n, 1), l.Pages)
	l.Items = l.Items[(l.Page-1)*size : min(l.Page*size, l.Total)]
	link := func(n int) string { params.Set("page", strconv.Itoa(n)); return path + "?" + params.Encode() }
	if l.Page > 1 {
		l.Previous = link(l.Page - 1)
	}
	if l.Page < l.Pages {
		l.Next = link(l.Page + 1)
	}
	return l
}

// Fingerprint only the signed-in user’s visible list, never credentials.
func (l List) Fingerprint() string {
	h := sha256.New()
	json.NewEncoder(h).Encode(l)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (e Entry) filters() [3]string { return [3]string{e.Type, e.AccountID, e.Status} }
