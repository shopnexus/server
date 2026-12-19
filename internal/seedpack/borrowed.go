package seedpack

// Borrowed returns, for each listing, the indexes of its photos after the
// first that another listing also shows: the legacy database attached other
// listings' photos as later ones. A listing's first photo always stays.
func Borrowed(ls []*Listing) [][]int {
	uses := map[string]int{}
	for _, l := range ls {
		for _, sha := range l.Photos {
			uses[sha]++
		}
	}
	out := make([][]int, len(ls))
	for i, l := range ls {
		for j, sha := range l.Photos {
			if j > 0 && uses[sha] > 1 {
				out[i] = append(out[i], j)
			}
		}
	}
	return out
}

// DropBorrowed removes the photos Borrowed finds and returns how many.
func DropBorrowed(ls []*Listing) int {
	n := 0
	for i, drop := range Borrowed(ls) {
		if len(drop) == 0 {
			continue
		}
		kept := make([]string, 0, len(ls[i].Photos)-len(drop))
		for j, sha := range ls[i].Photos {
			if len(drop) > 0 && drop[0] == j {
				drop = drop[1:]
				continue
			}
			kept = append(kept, sha)
		}
		n += len(ls[i].Photos) - len(kept)
		ls[i].Photos = kept
	}
	return n
}
