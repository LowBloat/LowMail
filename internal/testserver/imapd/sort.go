package imapd

import (
	"cmp"
	"slices"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// comparison puts two messages in order, with the result of cmp.Compare.
type comparison func(a, b *candidate) int

// sortKeys are the criteria of SORT (RFC 5256).
var sortKeys = map[string]comparison{
	"ARRIVAL": func(a, b *candidate) int { return a.InternalDate.Compare(b.InternalDate) },
	"CC":      func(a, b *candidate) int { return cmp.Compare(a.Data.Meta().SortCc, b.Data.Meta().SortCc) },
	"DATE":    func(a, b *candidate) int { return cmp.Compare(a.sentUnix(), b.sentUnix()) },
	"FROM":    func(a, b *candidate) int { return cmp.Compare(a.Data.Meta().SortFrom, b.Data.Meta().SortFrom) },
	"SIZE":    func(a, b *candidate) int { return cmp.Compare(a.Size(), b.Size()) },
	"SUBJECT": func(a, b *candidate) int { return cmp.Compare(a.Data.Meta().BaseSubject, b.Data.Meta().BaseSubject) },
	"TO":      func(a, b *candidate) int { return cmp.Compare(a.Data.Meta().SortTo, b.Data.Meta().SortTo) },
}

// parseSortCriteria reads "(REVERSE DATE SUBJECT)".
func parseSortCriteria(p *wire.Parser) ([]comparison, error) {
	words, err := p.AtomList()
	if err != nil {
		return nil, err
	}
	var criteria []comparison
	reverse := false
	for _, word := range words {
		if word == "REVERSE" {
			reverse = true
			continue
		}
		compare, ok := sortKeys[word]
		if !ok {
			return nil, bad("unknown sort key %s", word)
		}
		if reverse {
			reverse = false
			criteria = append(criteria, func(a, b *candidate) int { return compare(b, a) })
		} else {
			criteria = append(criteria, compare)
		}
	}
	if reverse || len(criteria) == 0 {
		return nil, bad("invalid sort criteria")
	}
	return criteria, nil
}

// sortCandidates sorts by the first criterion that tells two messages apart,
// and else by sequence number.
func sortCandidates(candidates []candidate, criteria []comparison) {
	slices.SortFunc(candidates, func(a, b candidate) int {
		for _, compare := range criteria {
			if n := compare(&a, &b); n != 0 {
				return n
			}
		}
		return cmp.Compare(a.seq, b.seq)
	})
}
