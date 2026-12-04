//go:build linux && !webkit2_41

package nativerender

// #cgo pkg-config: gtk+-3.0 webkit2gtk-4.0
// #cgo LDFLAGS: -lm
import "C"
