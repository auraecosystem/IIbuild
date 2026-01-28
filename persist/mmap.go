package persist

import (
	"math/rand/v2"
	"os"
)

func mmapAnonymous(length int64) (uintptr, error) {
	// Try to use random addresses to prevent it from always giving you the same address,
	// which could result in collisions.
	// The address space is large enough that this seems highly unlikely to break
	var err error = nil
	success := false
	for i := 0; i < 20; i++ {
		// Modern CPUs only support up to 48 bits in the address space.
		// And only the first 47 bits are allowed for mmap.
		ptr := uintptr(rand.Uint64()) & 0x00007FFFFFFFFFFF
		// Ensure that our request is page-aligned.
		ptr = ptr & ^(uintptr(os.Getpagesize()) - 1)
		success, err = mmapAnonymousAt(ptr, length)
		if err != nil {
			return 0, err
		}
		if success {
			return ptr, nil
		}
	}
	return 0, err
}
