package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var recyclePathFunc = recycleWindows
var errRecycle = errors.New("Windows Recycle Bin unavailable")

// A published .init- directory is retryable. Keep every manifest until
// the last payload has left the store, including after interrupted cleanup.
func recyclePackage(root string) error {
	if remoteActive() {
		return errRemote
	}
	var dirs, meta, payload []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		parent := filepath.Dir(path)
		if d.Name() == "manifest.json" && (parent == root || filepath.Dir(parent) == root && txPattern.MatchString(filepath.Base(parent))) {
			meta = append(meta, path)
			return nil
		}
		payload = append(payload, path)
		return nil
	})
	if err != nil {
		return err
	}
	// Publish every transaction state before handing the first file to Shell.
	for _, path := range meta {
		if len(payload) == 0 {
			break
		} // An unpublished intent can have a torn manifest and no payload.
		dir := filepath.Dir(path)
		id := strings.TrimPrefix(filepath.Base(dir), ".init-")
		m, err := readUndoManifest(dir, id)
		if err != nil {
			return err
		}
		if m.State != txRecycling {
			m.State = txRecycling
			if err = saveManifest(dir, &m); err != nil {
				return err
			}
		}
	}
	for _, path := range payload {
		pin, err := pinPath(path, false, true)
		if err != nil {
			return err
		}
		pin.close()
		if remoteActive() {
			return errRemote
		}
		if err = recyclePathFunc(path); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if _, err = os.Lstat(path); !os.IsNotExist(err) {
			return errRecycle
		}
	}
	for _, p := range meta {
		if err = os.Remove(p); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		// Windows can keep a child delete-pending until its last handle closes.
		// Retry only the empty directory removal, never the Shell operation.
		err = syscall.Rmdir(dirs[i])
		for delay := 10 * time.Millisecond; errors.Is(err, syscall.ERROR_DIR_NOT_EMPTY) && delay <= 160*time.Millisecond; delay *= 2 {
			time.Sleep(delay)
			err = syscall.Rmdir(dirs[i])
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// IFileOperation, shobjidl.h. No permanent-delete fallback.
func recycleWindows(path string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 2)
	if int32(hr) < 0 {
		return errRecycle
	}
	defer procCoUninitialize.Call()
	cls := winGUID{0x3ad05575, 0x8857, 0x4850, [8]byte{0x92, 0x77, 0x11, 0xb8, 0x5b, 0xdb, 0x8e, 0x09}}
	iid := winGUID{0x947aab5f, 0x0a5c, 0x4c13, [8]byte{0xb4, 0xd6, 0x4b, 0xf7, 0x83, 0x6f, 0xc9, 0xf8}}
	itemID := winGUID{0x43826d1e, 0xe718, 0x42ee, [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
	var op *shellFileOperation
	var item *struct{ vt *[3]uintptr }
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&cls)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&op)))
	if int32(hr) < 0 {
		return errRecycle
	}
	defer syscall.SyscallN(op.vt[2], uintptr(unsafe.Pointer(op)))
	hr, _, _ = shell32.NewProc("SHCreateItemFromParsingName").Call(uintptr(unsafe.Pointer(u16ptr(path))), 0, uintptr(unsafe.Pointer(&itemID)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 {
		return errRecycle
	}
	defer syscall.SyscallN(item.vt[2], uintptr(unsafe.Pointer(item)))
	const wantNukeWarning = 0x4000
	const flags = wantNukeWarning | 0x80000 | 0x400 | 0x40 | 0x10 | 4 // RECYCLEONDELETE, NOERRORUI, ALLOWUNDO, NOCONFIRMATION, SILENT
	hr, _, _ = syscall.SyscallN(op.vt[5], uintptr(unsafe.Pointer(op)), flags)
	if int32(hr) < 0 {
		return errRecycle
	}
	return op.recycle(uintptr(unsafe.Pointer(item)))
}

type shellFileOperation struct{ vt *[23]uintptr }

func (op *shellFileOperation) recycle(item uintptr) (err error) {
	sink := newRecycleSink()
	defer sink.release()

	self := uintptr(unsafe.Pointer(op))
	hr, _, _ := syscall.SyscallN(op.vt[3], self, uintptr(unsafe.Pointer(sink)), uintptr(unsafe.Pointer(&sink.cookie)))
	if int32(hr) < 0 {
		return errRecycle
	}
	defer func() {
		hr, _, _ := syscall.SyscallN(op.vt[4], self, uintptr(sink.cookie))
		if int32(hr) < 0 {
			err = errRecycle
		}
	}()
	hr, _, _ = syscall.SyscallN(op.vt[18], self, item, 0)
	if int32(hr) < 0 {
		return errRecycle
	}
	hr, _, _ = syscall.SyscallN(op.vt[21], uintptr(unsafe.Pointer(op)))
	if int32(hr) < 0 {
		return errRecycle
	}

	hr, _, _ = syscall.SyscallN(op.vt[22], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&sink.aborted)))
	if int32(hr) < 0 || sink.aborted != 0 || !sink.confirmed() {
		return errRecycle
	}
	return nil
}

// One advised operation queues exactly one item. Missing or extra callbacks
// cannot be credited to a different payload. Shell may change flags in flight.
const recycleIfPossible = 0x80 // TSF_DELETE_RECYCLE_IF_POSSIBLE

func preRecycle(_ uintptr, flags uint32, _ uintptr) uintptr {
	if flags&recycleIfPossible == 0 || flags&0x400 != 0 { // TSF_MOVE_AS_COPY_DELETE
		return 0x80004004
	} // E_ABORT
	return 0
}

type recycleSink struct {
	vt             *[19]uintptr
	refs           atomic.Int32
	pin            runtime.Pinner
	mu             sync.Mutex
	posted, failed bool
	// Shell may reenter Go and grow the stack while writing these out parameters.
	cookie  uint32
	aborted int32
}

// NewCallback trampolines are permanent. Share one vtable, and keep each
// pinned receiver rooted only until its last COM reference is released.
var liveRecycleSinks sync.Map

func newRecycleSink() *recycleSink {
	s := &recycleSink{vt: recycleVT}
	s.refs.Store(1)
	s.pin.Pin(s)
	liveRecycleSinks.Store(s, struct{}{})
	return s
}

func (s *recycleSink) addRef() uintptr { return uintptr(s.refs.Add(1)) }
func (s *recycleSink) release() uintptr {
	n := s.refs.Add(-1)
	if n == 0 {
		liveRecycleSinks.Delete(s)
		s.pin.Unpin()
	}
	return uintptr(n)
}

func (s *recycleSink) postDelete(flags uint32, item uintptr, hr int32, created uintptr) uintptr {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = s.failed || s.posted || item == 0 || hr < 0 || created == 0 || preRecycle(0, flags, item) != 0
	s.posted = true
	return 0
}
func (s *recycleSink) confirmed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posted && !s.failed
}

func recycleQuery(self *recycleSink, iid *winGUID, out *uintptr) uintptr {
	if out == nil || iid == nil {
		return 0x80004003
	}
	unknown := winGUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	sink := winGUID{0x04b0f1a7, 0x9490, 0x44bc, [8]byte{0x96, 0xe1, 0x42, 0x96, 0xa3, 0x12, 0x52, 0xe2}}
	if *iid != unknown && *iid != sink {
		*out = 0
		return 0x80004002
	}
	self.addRef()
	*out = uintptr(unsafe.Pointer(self))
	return 0
}

var recycleVT = func() *[19]uintptr {
	one := syscall.NewCallback(func(uintptr) uintptr { return 0 })
	two := syscall.NewCallback(func(uintptr, uintptr) uintptr { return 0 })
	three := syscall.NewCallback(func(uintptr, uintptr, uintptr) uintptr { return 0 })
	four := syscall.NewCallback(func(uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	five := syscall.NewCallback(func(uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	six := syscall.NewCallback(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	seven := syscall.NewCallback(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	eight := syscall.NewCallback(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	return &[19]uintptr{
		syscall.NewCallback(recycleQuery), syscall.NewCallback((*recycleSink).addRef), syscall.NewCallback((*recycleSink).release),
		one, two, // StartOperations, FinishOperations
		four, six, five, seven, five, seven, // Pre/Post Rename, Move, Copy
		syscall.NewCallback(preRecycle), syscall.NewCallback((*recycleSink).postDelete),
		four, eight, // Pre/Post NewItem
		three, one, one, one, // UpdateProgress, Reset/Pause/ResumeTimer
	}
}()
