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
	WorkflowPrevious, WorkflowNext string
	WorkflowTotal                  int
	Workflows                      []Entry
	Items                          []Entry
	Fingerprint                    string
	Demo, Filtered                 bool
	Path, Previous, Next           string
	Total, Page, Pages             int
	Filters                        []Filter
}

const PageSize = 25

// Groups contain counts only for authorized type, Connection and status combinations.
type Group struct {
	Type, Account, Status, Execution string
	Count                            int
}

// HistoryPath also offers the execution filter.
const HistoryPath = "/history"

func NewList(path string, query url.Values, groups []Group) List {
	return newList(path, query, groups, 0)
}

func NewHistoryList(query url.Values, groups []Group, workflows int) List {
	return newList(HistoryPath, query, groups, workflows)
}

func newList(path string, query url.Values, groups []Group, workflows int) List {
	l := List{Path: path, Total: workflows}
	params := url.Values{}
	filters := []Filter{{Name: "type", Label: "Action type"}, {Name: "account", Label: "Account"}, {Name: "status", Label: "Status"}}
	if path == HistoryPath {
		filters[2].Label = "Decision or workflow state"
		filters = append(filters, Filter{Name: "execution", Label: "Execution"})
	}
	options := make([]map[string]bool, len(filters))
	for i, f := range filters {
		options[i] = map[string]bool{}
		f.Value = query.Get(f.Name)
		if f.Value != "" {
			params.Set(f.Name, f.Value)
			l.Filtered = true
		}
		l.Filters = append(l.Filters, f)
	}
	for _, group := range groups {
		match := true
		for i, value := range []string{group.Type, group.Account, group.Status, group.Execution}[:len(filters)] {
			// Undecided and rejected actions have no execution state.
			if value != "" {
				options[i][value] = true
			}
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

func (l List) InboxCount() int { return l.Total + l.WorkflowTotal }
