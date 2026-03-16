package main

import (
	"fmt"
	"strings"
)

func valueLooksLikeDirOrig(value string) bool {
	if value == "" {
		return true
	}

	// Count the number of dots at the end of the string.
	numDots := 0
	valLen := len(value)
	for numDots < valLen && value[valLen-numDots-1] == '.' {
		numDots++
	}

	if numDots == valLen {
		return true // String is all dots.
	}

	// String is a slash followed by 0 or more dots.
	if value[valLen-numDots-1] == '/' {
		return true
	}

	return false
}

func valueLooksLikeDirNew(value string) bool {
    trimmed := strings.TrimRight(value, ".")
    return trimmed == "" || strings.HasSuffix(trimmed, "/")
}

func main() {
	cases := []string{
		"",
		".",
		"..",
		"...",
		"/",
		"/.",
		"/..",
		"/...",
		"a/b/c",
		"a/b/c/",
		"foo.",
		"foo/.",
		"foo/..",
		"foo/bar",
		"foo/bar.",
		"foo/bar..",
	}

	for _, c := range cases {
		orig := valueLooksLikeDirOrig(c)
		newR := valueLooksLikeDirNew(c)
		if orig != newR {
			fmt.Printf("MISMATCH for %q: orig=%v, new=%v\n", c, orig, newR)
		}
	}
	fmt.Println("Done")
}
