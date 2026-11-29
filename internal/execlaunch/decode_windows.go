//go:build windows

package execlaunch

import (
	"unicode/utf8"
	"unsafe"
)

const mbErrInvalidChars = 0x00000008

var (
	procGetOEMCP            = kernel32DLL.NewProc("GetOEMCP")
	procGetACP              = kernel32DLL.NewProc("GetACP")
	procMultiByteToWideChar = kernel32DLL.NewProc("MultiByteToWideChar")
)

// DecodeConsoleOutput decodes console/subprocess output on Windows, preserving
// valid UTF-8 and falling back to OEM then ANSI codepages via Win32 MultiByteToWideChar.
func DecodeConsoleOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	oemCP, _, _ := procGetOEMCP.Call()
	ansiCP, _, _ := procGetACP.Call()
	codepages := make([]uint32, 0, 2)
	if oemCP != 0 {
		codepages = append(codepages, uint32(oemCP))
	}
	if ansiCP != 0 && uint32(ansiCP) != uint32(oemCP) {
		codepages = append(codepages, uint32(ansiCP))
	}
	for _, cp := range codepages {
		if decoded, ok := decodeWindowsCodepage(raw, cp, mbErrInvalidChars); ok {
			return decoded
		}
	}
	for _, cp := range codepages {
		if decoded, ok := decodeWindowsCodepage(raw, cp, 0); ok {
			return decoded
		}
	}
	return string(raw)
}

func decodeWindowsCodepage(raw []byte, cp, flags uint32) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	n, _, _ := procMultiByteToWideChar.Call(
		uintptr(cp),
		uintptr(flags),
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		0,
		0,
	)
	if n == 0 {
		return "", false
	}
	buf := make([]uint16, int(n))
	written, _, _ := procMultiByteToWideChar.Call(
		uintptr(cp),
		uintptr(flags),
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(&buf[0])),
		n,
	)
	if written == 0 {
		return "", false
	}
	// Convert UTF-16 code units cleanly using standard stdlib unicode/utf16 or windows.UTF16ToString.
	return utf16SliceToString(buf[:int(written)]), true
}

func utf16SliceToString(s []uint16) string {
	for i, v := range s {
		if v == 0 {
			s = s[:i]
			break
		}
	}
	var out []rune
	out = make([]rune, 0, len(s))
	for i := 0; i < len(s); i++ {
		r := s[i]
		if r >= 0xD800 && r <= 0xDBFF && i+1 < len(s) && s[i+1] >= 0xDC00 && s[i+1] <= 0xDFFF {
			combined := 0x10000 + (rune(r-0xD800) << 10) + rune(s[i+1]-0xDC00)
			out = append(out, combined)
			i++
			continue
		}
		if r >= 0xD800 && r <= 0xDFFF {
			out = append(out, '\uFFFD')
			continue
		}
		out = append(out, rune(r))
	}
	return string(out)
}
