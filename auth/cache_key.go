// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"io"
	"math"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"
)

const (
	cacheDomainAuto  = "dexpace.auth.cache.v1.auto"
	cacheDomainNamed = "dexpace.auth.cache.v1.named"
)

// privateCacheKey is the only key in a cache owned by a single policy, which
// needs neither the salt nor the ID registry.
const privateCacheKey = "private"

// firstPageSize bounds the addresses that the Go runtime treats as invalid
// pointers (minLegalPointer in runtime/malloc.go).
const firstPageSize = 4096

const (
	credModeUnique byte = 0
	credModeValue  byte = 1
)

const (
	tagBool byte = iota + 1
	tagInt
	tagUint
	tagFloat
	tagComplex
	tagString
	tagArray
	tagStruct
	tagNilPtr
	tagPtr
	tagNilChan
	tagChan
	tagNilInterface
	tagInterface
	tagNilUnsafePtr
	tagUnique
)

// processSaltOnce and processSaltVal are zero-initialized so importing package
// auth performs zero package-level initialization work (no auth.init symbol).
var (
	processSaltOnce sync.Once
	processSaltVal  [32]byte
)

// processSalt lazily generates a 256-bit random salt once per process so
// auto-derived cache keys cannot collide across processes sharing an external
// or on-disk TokenCache.
func processSalt() [32]byte {
	processSaltOnce.Do(func() {
		_, _ = rand.Read(processSaltVal[:]) // never fails; the runtime aborts instead
	})
	return processSaltVal
}

// defaultIDRegistry holds process-wide type and pointer IDs for auto-derived
// cache keys. Its zero value is ready to use with no package-level init work.
var defaultIDRegistry idRegistry

// idRegistry maps Go runtime types and live heap/global object identities to
// monotonic uint64 IDs without keeping pointed-to credentials alive.
type idRegistry struct {
	uniqueSeq atomic.Uint64

	typeMu     sync.RWMutex
	nextTypeID uint64
	typeIDs    map[reflect.Type]uint64

	ptrMu     sync.Mutex
	nextPtrID uint64
	ptrs      map[weak.Pointer[byte]]uint64
}

type ptrCleanupArg struct {
	reg *idRegistry
	wp  weak.Pointer[byte]
}

func cleanupPtrID(arg *ptrCleanupArg) {
	arg.reg.deletePtr(arg.wp)
}

// tryAttachCleanup converts rv's pointer to *byte and registers a cleanup
// before weak.Make is ever called. runtime.AddCleanup cleanly panics on
// pointers outside the Go heap and data segments (such as .rodata *abi.Type
// from reflect.Type/reflect.Value, unsafe.StringData literals, syscall.Mmap,
// cgo, or arena pointers), whereas weak.Make would fatally runtime.throw.
func tryAttachCleanup(rv reflect.Value, box *ptrCleanupArg) (bptr *byte, cleanup runtime.Cleanup, ok bool) {
	defer func() {
		if recover() != nil {
			bptr = nil
			cleanup = runtime.Cleanup{}
			ok = false
		}
	}()
	// A pointer to an opaque C struct may hold any integer. The runtime aborts if
	// it finds one from the never-mapped first page in an ordinary Go pointer, and
	// Pointer panics on one that looks like a Go heap address.
	if rv.Pointer() < firstPageSize {
		return nil, runtime.Cleanup{}, false
	}
	bptr = (*byte)(rv.UnsafePointer())
	cleanup = runtime.AddCleanup(bptr, cleanupPtrID, box)
	return bptr, cleanup, true
}

func (r *idRegistry) nextUnique() uint64 {
	return r.uniqueSeq.Add(1)
}

// typeID returns a stable per-registry ID for t, distinguishing distinct
// reflect.Type values even when they share a name across scopes.
func (r *idRegistry) typeID(t reflect.Type) uint64 {
	r.typeMu.RLock()
	id, ok := r.typeIDs[t]
	r.typeMu.RUnlock()
	if ok {
		return id
	}

	r.typeMu.Lock()
	defer r.typeMu.Unlock()
	if id, ok := r.typeIDs[t]; ok {
		return id
	}
	r.nextTypeID++
	id = r.nextTypeID
	if r.typeIDs == nil {
		r.typeIDs = make(map[reflect.Type]uint64)
	}
	r.typeIDs[t] = id
	return id
}

// ptrID returns a stable ID for the live Go heap or global object pointed to by
// rv, which must be a non-nil reflect.Pointer or reflect.Chan. Using
// weak.Pointer[byte] as the map key guarantees immunity to ABA address reuse
// (each object lifetime has a distinct canonical weak handle) and avoids keeping
// the target alive; runtime.AddCleanup deletes the entry once the object is
// collected.
//
// It reports ok=false for pointers to memory that Go does not manage, for which
// callers fall back to a unique per-policy key.
func (r *idRegistry) ptrID(rv reflect.Value) (uint64, bool) {
	// The *byte is an identity only and is never dereferenced, so any element
	// type is fine, including zero-sized ones: the runtime gives &T{} one shared
	// address, equal under ==, and tells interior zero-sized fields apart.
	// weak.Make is safe only once tryAttachCleanup has succeeded.
	box := &ptrCleanupArg{reg: r}
	bptr, cleanup, ok := tryAttachCleanup(rv, box)
	if !ok {
		return 0, false
	}
	wp := weak.Make(bptr)

	r.ptrMu.Lock()
	if id, exists := r.ptrs[wp]; exists {
		r.ptrMu.Unlock()
		cleanup.Stop()
		runtime.KeepAlive(bptr)
		return id, true
	}
	r.nextPtrID++
	id := r.nextPtrID
	if r.ptrs == nil {
		r.ptrs = make(map[weak.Pointer[byte]]uint64)
	}
	box.wp = wp
	r.ptrs[wp] = id
	r.ptrMu.Unlock()

	runtime.KeepAlive(bptr)
	return id, true
}

func (r *idRegistry) deletePtr(wp weak.Pointer[byte]) {
	r.ptrMu.Lock()
	delete(r.ptrs, wp)
	r.ptrMu.Unlock()
}

func (r *idRegistry) ptrCount() int {
	r.ptrMu.Lock()
	n := len(r.ptrs)
	r.ptrMu.Unlock()
	return n
}

// autoCacheKey derives a per-process, credential-scoped cache key for
// NewBearerTokenPolicyWithCache.
func autoCacheKey(cred TokenCredential, scopes []string) string {
	return autoCacheKeyWithSalt(&defaultIDRegistry, processSalt(), cred, scopes)
}

func autoCacheKeyWithSalt(reg *idRegistry, salt [32]byte, cred TokenCredential, scopes []string) string {
	mac := hmac.New(sha256.New, salt[:])
	writeFramedString(mac, cacheDomainAuto)
	reg.writeCredential(mac, cred)
	writeFramedScopes(mac, scopes)
	return hex.EncodeToString(mac.Sum(nil))
}

// namedCacheKey derives a deterministic, cross-process cache key for
// NewCachedBearerTokenPolicy.
func namedCacheKey(identity string, scopes []string) string {
	h := sha256.New()
	writeFramedString(h, cacheDomainNamed)
	writeFramedString(h, identity)
	writeFramedScopes(h, scopes)
	return hex.EncodeToString(h.Sum(nil))
}

func (r *idRegistry) writeCredential(h hash.Hash, cred TokenCredential) {
	if cred == nil {
		writeByte(h, credModeUnique)
		writeUint64(h, r.nextUnique())
		return
	}
	rv := reflect.ValueOf(cred)
	if !rv.Comparable() {
		writeByte(h, credModeUnique)
		writeUint64(h, r.nextUnique())
		return
	}
	writeByte(h, credModeValue)
	r.writeValue(h, rv)
}

// writeValue hashes rv so that two values hash alike only if they are equal
// under ==. A value whose identity cannot be established safely hashes to
// something new each time, which costs a cache miss but never shares a token.
func (r *idRegistry) writeValue(h hash.Hash, rv reflect.Value) {
	writeUint64(h, r.typeID(rv.Type()))

	switch rv.Kind() {
	case reflect.Bool:
		writeByte(h, tagBool)
		if rv.Bool() {
			writeByte(h, 1)
		} else {
			writeByte(h, 0)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		writeByte(h, tagInt)
		writeInt64(h, rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		writeByte(h, tagUint)
		writeUint64(h, rv.Uint())
	case reflect.Float32, reflect.Float64:
		r.writeFloat64(h, rv.Float())
	case reflect.Complex64, reflect.Complex128:
		c := rv.Complex()
		writeByte(h, tagComplex)
		r.writeFloat64(h, real(c))
		r.writeFloat64(h, imag(c))
	case reflect.String:
		writeByte(h, tagString)
		writeFramedString(h, rv.String())
	case reflect.Array:
		writeByte(h, tagArray)
		writeInt64(h, int64(rv.Len()))
		for i := range rv.Len() {
			r.writeValue(h, rv.Index(i))
		}
	case reflect.Struct:
		writeByte(h, tagStruct)
		t := rv.Type()
		for i := range rv.NumField() {
			// Go's == operator ignores blank fields; match its semantics.
			if t.Field(i).Name == "_" {
				continue
			}
			r.writeValue(h, rv.Field(i))
		}
	case reflect.Pointer:
		if rv.IsNil() {
			writeByte(h, tagNilPtr)
			return
		}
		id, ok := r.ptrID(rv)
		if !ok {
			writeByte(h, tagUnique)
			writeUint64(h, r.nextUnique())
			return
		}
		writeByte(h, tagPtr)
		writeUint64(h, id)
	case reflect.Chan:
		if rv.IsNil() {
			writeByte(h, tagNilChan)
			return
		}
		id, ok := r.ptrID(rv)
		if !ok {
			writeByte(h, tagUnique)
			writeUint64(h, r.nextUnique())
			return
		}
		writeByte(h, tagChan)
		writeUint64(h, id)
	case reflect.Interface:
		if rv.IsNil() {
			writeByte(h, tagNilInterface)
			return
		}
		writeByte(h, tagInterface)
		r.writeValue(h, rv.Elem())
	case reflect.UnsafePointer:
		if rv.IsNil() {
			writeByte(h, tagNilUnsafePtr)
			return
		}
		// Nothing says what an unsafe.Pointer points to, or that it is a pointer
		// at all, so do not hand it to the runtime.
		writeByte(h, tagUnique)
		writeUint64(h, r.nextUnique())
	default:
		writeByte(h, tagUnique)
		writeUint64(h, r.nextUnique())
	}
}

func (r *idRegistry) writeFloat64(h hash.Hash, f float64) {
	if math.IsNaN(f) {
		writeByte(h, tagUnique)
		writeUint64(h, r.nextUnique())
		return
	}
	if f == 0 {
		// Normalize -0.0 to +0.0 to match Go's == operator.
		f = 0
	}
	writeByte(h, tagFloat)
	writeUint64(h, math.Float64bits(f))
}

func writeByte(h hash.Hash, b byte) {
	buf := [1]byte{b}
	_, _ = h.Write(buf[:])
}

func writeUint64(h hash.Hash, v uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	_, _ = h.Write(buf[:])
}

func writeInt64(h hash.Hash, v int64) {
	var buf [binary.MaxVarintLen64]byte
	_, _ = h.Write(binary.AppendVarint(buf[:0], v))
}

func writeFramedString(h hash.Hash, s string) {
	writeInt64(h, int64(len(s)))
	_, _ = io.WriteString(h, s)
}

func writeFramedScopes(h hash.Hash, scopes []string) {
	writeInt64(h, int64(len(scopes)))
	for _, s := range scopes {
		writeFramedString(h, s)
	}
}
