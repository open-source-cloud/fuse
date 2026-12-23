package pdf

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrBadPages is returned for a page selection that cannot be read or is out of range
var ErrBadPages = errors.New("pages must be 1 based numbers and ranges such as 1-3,7")

// ParsePages turns a 1 based selection such as "1-3,7" into 0 based page numbers, in the order
// given. "5-" means from 5 to the end. An empty selection means every page.
func ParsePages(spec string, count int) ([]int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return allPages(count), nil
	}
	var pages []int
	for _, item := range strings.Split(spec, ",") {
		first, last, err := parseRange(strings.TrimSpace(item), count)
		if err != nil {
			return nil, err
		}
		if len(pages)+last-first+1 > max(count, 1)*2 {
			return nil, fmt.Errorf("%w: the selection repeats too many pages", ErrBadPages)
		}
		for p := first; p <= last; p++ {
			pages = append(pages, p-1)
		}
	}
	return pages, nil
}

func parseRange(item string, count int) (first, last int, err error) {
	from, to, isRange := strings.Cut(item, "-")
	first, err = strconv.Atoi(strings.TrimSpace(from))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %q", ErrBadPages, item)
	}
	last = first
	if isRange {
		if to = strings.TrimSpace(to); to == "" {
			last = count
		} else if last, err = strconv.Atoi(to); err != nil {
			return 0, 0, fmt.Errorf("%w: %q", ErrBadPages, item)
		}
	}
	if first < 1 || last < first || last > count {
		return 0, 0, fmt.Errorf("%w: %q, the file has %d pages", ErrBadPages, item, count)
	}
	return first, last, nil
}
