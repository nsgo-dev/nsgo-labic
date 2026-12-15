package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// listPageSize is fixed for every paginated table.
const listPageSize = 20

type pagerView struct {
	Label   string
	Page    int
	Pages   int
	Total   int
	PerPage int
	PrevURL string
	NextURL string
}

func parsePage(r *http.Request, key string) int {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return 1
	}
	page, err := strconv.Atoi(value)
	if err != nil || page < 1 {
		return 1
	}
	return page
}

func pageCount(total, size int) int {
	if total <= 0 || size <= 0 {
		return 1
	}
	pages := total / size
	if total%size != 0 {
		pages++
	}
	return pages
}

func clampPage(page, pages int) int {
	if page < 1 {
		return 1
	}
	if page > pages {
		return pages
	}
	return page
}

// pagedList reads one page, clamps an out-of-range page to the last page and
// returns the pager links for the request path.
func pagedList[T any](r *http.Request, path, key, anchor, label string, fetch func(limit, offset int) ([]T, int, error)) ([]T, pagerView, error) {
	page := parsePage(r, key)
	items, total, err := fetch(listPageSize, (page-1)*listPageSize)
	if err != nil {
		return nil, pagerView{}, err
	}
	pages := pageCount(total, listPageSize)
	clamped := clampPage(page, pages)
	if clamped != page {
		items, total, err = fetch(listPageSize, (clamped-1)*listPageSize)
		if err != nil {
			return nil, pagerView{}, err
		}
	}
	return items, buildPager(r, path, key, anchor, label, clamped, total), nil
}

func buildPager(r *http.Request, path, key, anchor, label string, page, total int) pagerView {
	pages := pageCount(total, listPageSize)
	page = clampPage(page, pages)
	pager := pagerView{Label: label, Page: page, Pages: pages, Total: total, PerPage: listPageSize}
	if page > 1 {
		pager.PrevURL = pageURL(r, path, key, page-1, anchor)
	}
	if page < pages {
		pager.NextURL = pageURL(r, path, key, page+1, anchor)
	}
	return pager
}

// pageURL keeps every other query parameter and moves the anchor to the end.
func pageURL(r *http.Request, path, key string, page int, anchor string) string {
	query := url.Values{}
	for name, values := range r.URL.Query() {
		for _, value := range values {
			query.Add(name, value)
		}
	}
	if page <= 1 {
		query.Del(key)
	} else {
		query.Set(key, strconv.Itoa(page))
	}
	target := path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	if anchor != "" {
		target += "#" + anchor
	}
	return target
}
