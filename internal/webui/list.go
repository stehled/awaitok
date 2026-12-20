package webui

import (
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
	Fingerprint          string
	Demo, Filtered       bool
	Path, Previous, Next string
	Total, Page, Pages   int
	Filters              []Filter
}

const PageSize = 25

// Groups contain counts only for authorized type, Connection and status combinations.
type Group struct {
	Type, Account, Status string
	Count                 int
}

func NewList(path string, query url.Values, groups []Group) List {
	l := List{Path: path}
	params := url.Values{}
	options := [3]map[string]bool{{}, {}, {}}
	for i, key := range []string{"type", "account", "status"} {
		f := Filter{Name: key, Label: []string{"Action type", "Account", "Status"}[i], Value: query.Get(key)}
		if f.Value != "" {
			params.Set(key, f.Value)
			l.Filtered = true
		}
		l.Filters = append(l.Filters, f)
	}
	for _, group := range groups {
		match := true
		for i, value := range []string{group.Type, group.Account, group.Status} {
			options[i][value] = true
			if want := l.Filters[i].Value; want != "" && want != value {
				match = false
			}
		}
		if match {
			l.Total += group.Count
		}
	}
	for i, opt := range options {
		l.Filters[i].Options = slices.Sorted(maps.Keys(opt))
	}
	l.Pages = max(1, (l.Total+PageSize-1)/PageSize)
	n, _ := strconv.Atoi(query.Get("page"))
	l.Page = min(max(n, 1), l.Pages)
	link := func(n int) string { params.Set("page", strconv.Itoa(n)); return path + "?" + params.Encode() }
	if l.Page > 1 {
		l.Previous = link(l.Page - 1)
	}
	if l.Page < l.Pages {
		l.Next = link(l.Page + 1)
	}
	return l
}
