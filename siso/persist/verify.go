package persist

import (
	"fmt"
	"reflect"
	"unsafe"
)

// Verify checks if a Root is a valid object.
// This means that it cannot refer to any objects outside of the buffer.
// This function is not intended to be called in production.
// It is designed to catch issues in the code, assertion-style, where you
// accidentally forget to allocate something inside the buffer and have it on
// the heap instead.
func (a *Allocator[T]) Verify() error {
	val := reflect.ValueOf(a.root)
	visited := make(map[reflect.Value]struct{})
	return a.verifyValue(val.Elem(), visited, "root")
}

func (a *Allocator[T]) isInBuf(p unsafe.Pointer) bool {
	addr := uintptr(p)
	return addr >= a.base && addr < a.end
}

func (a *Allocator[T]) verifyValue(val reflect.Value, visited map[reflect.Value]struct{}, path string) error {
	if !val.IsValid() {
		return nil
	}
	if _, ok := visited[val]; ok {
		return nil
	}
	visited[val] = struct{}{}

	switch val.Kind() {
	case reflect.Interface, reflect.Chan, reflect.Func, reflect.Map:
		if val.IsNil() {
			return nil
		}
		return fmt.Errorf("Field %s has invalid type %s", path, val.Type().String())
	case reflect.Ptr, reflect.UnsafePointer:
		if val.IsNil() {
			return nil
		}
		if !a.isInBuf(val.UnsafePointer()) {
			return fmt.Errorf("pointer points outside buffer: %s", path)
		}
		return a.verifyValue(val.Elem(), visited, path)
	case reflect.Slice, reflect.Array:
		if val.Len() == 0 {
			return nil
		}
		ptr := val.Pointer()
		// Check the slice data pointer
		if val.Kind() == reflect.Slice && !a.isInBuf(unsafe.Pointer(ptr)) {
			return fmt.Errorf("Slice is stored outside of buffer: %s", path)
		}
		// Optionally, check elements if they are not primitives
		for i := 0; i < val.Len(); i++ {
			err := a.verifyValue(val.Index(i), visited, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return err
			}
		}

	case reflect.String:
		s := val.String()
		if len(s) == 0 {
			return nil
		}
		strHdr := (*reflect.StringHeader)(unsafe.Pointer(&s))
		if !a.isInBuf(unsafe.Pointer(strHdr.Data)) {
			return fmt.Errorf("string data points outside buffer: %s", path)
		}
	case reflect.Struct:
		for i := 0; i < val.NumField(); i++ {
			f := val.Field(i)
			fName := val.Type().Field(i).Name
			err := a.verifyValue(f, visited, fmt.Sprintf("%s.%s", path, fName))
			if err != nil {
				return err
			}
		}
	}
	return nil
}
