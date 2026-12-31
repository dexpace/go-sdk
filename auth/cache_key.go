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
	cacheDomainAuto    = "dexpace.auth.cache.v1.auto"
	cacheDomainNamed   = "dexpace.auth.cache.v1.named"
	cacheDomainPrivate = "dexpace.auth.cache.v1.private"
)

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
	tagZeroSizedPtr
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
		if _, err := rand.Read(processSaltVal[:]); err != nil {
			panic("auth: failed to generate token cache salt: " + err.Error())
		}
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
	if arg.reg != nil {
		arg.reg.deletePtr(arg.wp)
	}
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
// rv (which must be a non-nil reflect.Pointer with Elem().Size() > 0 or a
// non-nil reflect.Chan). Using weak.Pointer[byte] as the map key guarantees
// immunity to ABA address reuse (each object lifetime has a distinct canonical
// weak handle) and avoids keeping the target alive; runtime.AddCleanup deletes
// the entry once the object is collected.
//
// It reports ok=false for pointers outside the Go heap and data segments (such
// as .rodata *abi.Type, unsafe.StringData literals, mmap, or cgo pointers),
// allowing callers to fall back to a unique per-policy key without crashing.
func (r *idRegistry) ptrID(rv reflect.Value, keep any) (uint64, bool) {
	// rv is a non-nil Go typed pointer to a non-zero-sized element or a non-nil
	// Go channel (heap-allocated hchan). Converting to *byte is valid because
	// byte has size 1 and alignment 1. Probe with runtime.AddCleanup before
	// calling weak.Make: AddCleanup panics recoverably on non-heap/non-data
	// pointers, while weak.Make would fatally runtime.throw.
	box := new(ptrCleanupArg)
	bptr, cleanup, ok := tryAttachCleanup(rv, box)
	if !ok {
		runtime.KeepAlive(keep)
		return 0, false
	}
	wp := weak.Make(bptr)

	r.ptrMu.Lock()
	if id, exists := r.ptrs[wp]; exists {
		r.ptrMu.Unlock()
		cleanup.Stop()
		runtime.KeepAlive(bptr)
		runtime.KeepAlive(keep)
		return id, true
	}
	r.nextPtrID++
	id := r.nextPtrID
	if r.ptrs == nil {
		r.ptrs = make(map[weak.Pointer[byte]]uint64)
	}
	box.reg = r
	box.wp = wp
	r.ptrs[wp] = id
	r.ptrMu.Unlock()

	runtime.KeepAlive(bptr)
	runtime.KeepAlive(keep)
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

// privateCacheKey derives a framed scope key for a policy that owns a private,
// unshared in-memory cache, avoiding global salt/registry work.
func privateCacheKey(scopes []string) string {
	h := sha256.New()
	writeFramedString(h, cacheDomainPrivate)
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
	r.writeValue(h, rv, cred)
}

func (r *idRegistry) writeValue(h hash.Hash, rv reflect.Value, keep any) {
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
			r.writeValue(h, rv.Index(i), keep)
		}
	case reflect.Struct:
		writeByte(h, tagStruct)
		t := rv.Type()
		for i := range rv.NumField() {
			// Go's == operator ignores blank fields; match its semantics.
			if t.Field(i).Name == "_" {
				continue
			}
			r.writeValue(h, rv.Field(i), keep)
		}
	case reflect.Pointer:
		if rv.IsNil() {
			writeByte(h, tagNilPtr)
			return
		}
		if rv.Type().Elem().Size() == 0 {
			// Deliberate trade-off: avoids (*byte)/AddCleanup on zero-sized
			// objects and matches &struct{}{} == &struct{}{} (runtime.zerobase),
			// at the cost of collapsing distinct interior pointers to zero-sized
			// struct fields.
			writeByte(h, tagZeroSizedPtr)
			return
		}
		id, ok := r.ptrID(rv, keep)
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
		id, ok := r.ptrID(rv, keep)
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
		elem := rv.Elem()
		if !elem.Comparable() {
			writeByte(h, tagUnique)
			writeUint64(h, r.nextUnique())
			return
		}
		writeByte(h, tagInterface)
		r.writeValue(h, elem, keep)
	case reflect.UnsafePointer:
		if rv.IsNil() {
			writeByte(h, tagNilUnsafePtr)
			return
		}
		// Never pass an arbitrary unsafe.Pointer to weak.Make/AddCleanup:
		// pointers outside the Go heap/data segments would crash the runtime.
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
