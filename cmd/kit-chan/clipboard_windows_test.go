package main

import (
	"slices"
	"testing"
)

func TestClipboardOwnership(t *testing.T) {
	for _, fail := range []string{"open", "alloc", "lock", "unlock", "empty", "set", "close", ""} {
		t.Run("failure_"+fail, func(t *testing.T) {
			var calls []string
			step := func(name string) bool { calls = append(calls, name); return name != fail }
			op := clipboardOps{
				openClipboard: func() bool { return step("open") },
				globalAlloc: func(n uintptr) uintptr {
					if n != 8 {
						t.Fatal(n)
					}
					if !step("alloc") {
						return 0
					}
					return 1
				},
				globalLock: func(h uintptr) uintptr {
					if h != 1 || !step("lock") {
						return 0
					}
					return 2
				},
				copyUTF16: func(p uintptr, u []uint16) {
					step("copy")
					if p != 2 || !slices.Equal(u, []uint16{'я', 0xd83d, 0xdc08, 0}) {
						t.Fatal("UTF-16")
					}
				},
				globalUnlock:     func(h uintptr) bool { return h == 1 && step("unlock") },
				emptyClipboard:   func() bool { return step("empty") },
				setClipboardData: func(h uintptr) bool { return h == 1 && step("set") },
				globalFree: func(h uintptr) {
					if h != 1 {
						t.Fatal(h)
					}
					step("free")
				},
				closeClipboard: func() bool { return step("close") },
			}
			if op.put("я🐈") != (fail == "") {
				t.Fatal("wrong result")
			}
			want := []string{"open", "alloc", "lock", "copy", "unlock", "empty", "set"}
			if i := slices.Index(want, fail); i >= 0 {
				want = want[:i+1]
			}
			if fail == "lock" || fail == "unlock" || fail == "empty" || fail == "set" {
				want = append(want, "free")
			}
			if fail != "open" {
				want = append(want, "close")
			}
			if !slices.Equal(calls, want) {
				t.Fatal(calls, want)
			}
		})
	}
}
