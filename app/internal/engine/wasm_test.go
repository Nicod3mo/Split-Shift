package engine

// A tiny WebAssembly assembler for tests: it builds WASI preview1 commands
// that echo stdin, print a fixed response with an exit code, or spin forever,
// so the wazero runner is exercised for real without the Rust core.

func uleb(n uint64) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func sleb(n int64) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if (n == 0 && b&0x40 == 0) || (n == -1 && b&0x40 != 0) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func wvec(items ...[]byte) []byte {
	out := uleb(uint64(len(items)))
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func wname(s string) []byte { return append(uleb(uint64(len(s))), s...) }

func wsection(id byte, content []byte) []byte {
	return append(append([]byte{id}, uleb(uint64(len(content)))...), content...)
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

const (
	opEnd      = 0x0b
	opCall     = 0x10
	opDrop     = 0x1a
	opI32Const = 0x41
	opI32Load  = 0x28
	opI32Store = 0x36
	opLoop     = 0x03
	opBr       = 0x0c
	fdRead     = 0
	fdWrite    = 1
	procExit   = 2
)

func i32(n int64) []byte   { return append([]byte{opI32Const}, sleb(n)...) }
func call(f int) []byte    { return append([]byte{opCall}, uleb(uint64(f))...) }
func le32(n uint32) []byte { return []byte{byte(n), byte(n >> 8), byte(n >> 16), byte(n >> 24)} }

// wasiModule assembles a module importing fd_read, fd_write and proc_exit
// (function indices 0, 1, 2), with one page of memory initialised with data
// at offset 0, and an exported _start running body.
func wasiModule(body []byte, data []byte) []byte {
	i32t := byte(0x7f)
	types := wsection(1, wvec(
		[]byte{0x60, 4, i32t, i32t, i32t, i32t, 1, i32t}, // fd_read / fd_write
		[]byte{0x60, 1, i32t, 0},                         // proc_exit
		[]byte{0x60, 0, 0},                               // _start
	))
	imports := wsection(2, wvec(
		cat(wname("wasi_snapshot_preview1"), wname("fd_read"), []byte{0x00, 0}),
		cat(wname("wasi_snapshot_preview1"), wname("fd_write"), []byte{0x00, 0}),
		cat(wname("wasi_snapshot_preview1"), wname("proc_exit"), []byte{0x00, 1}),
	))
	funcs := wsection(3, wvec([]byte{2}))
	memory := wsection(5, wvec([]byte{0x00, 1}))
	exports := wsection(7, wvec(
		cat(wname("memory"), []byte{0x02, 0}),
		cat(wname("_start"), []byte{0x00, 3}),
	))
	fn := cat([]byte{0}, body, []byte{opEnd}) // no locals
	code := wsection(10, wvec(cat(uleb(uint64(len(fn))), fn)))
	parts := [][]byte{[]byte("\x00asm\x01\x00\x00\x00"), types, imports, funcs, memory, exports, code}
	if len(data) > 0 {
		// One active segment for memory 0 at offset 0.
		seg := cat([]byte{0x00}, i32(0), []byte{opEnd}, uleb(uint64(len(data))), data)
		parts = append(parts, wsection(11, wvec(seg)))
	}
	return cat(parts...)
}

// writerModule prints msg on stdout, then exits with code (0 returns from
// _start normally, like a Rust main that returns).
func writerModule(msg string, code int) []byte {
	data := cat(le32(16), le32(uint32(len(msg))), make([]byte, 8), []byte(msg))
	body := cat(i32(1), i32(0), i32(1), i32(8), call(fdWrite), []byte{opDrop})
	if code != 0 {
		body = cat(body, i32(int64(code)), call(procExit))
	}
	return wasiModule(body, data)
}

// echoModule copies one read of stdin (up to 64 KiB - 1 KiB) to stdout.
func echoModule() []byte {
	const buf, bufLen = 1024, 65536 - 1024
	data := cat(le32(buf), le32(bufLen), make([]byte, 8), le32(buf), le32(0))
	body := cat(
		i32(0), i32(0), i32(1), i32(8), call(fdRead), []byte{opDrop},
		i32(20), i32(8), []byte{opI32Load, 2, 0}, []byte{opI32Store, 2, 0},
		i32(1), i32(16), i32(1), i32(24), call(fdWrite), []byte{opDrop},
	)
	return wasiModule(body, data)
}

// loopModule never exits.
func loopModule() []byte {
	return wasiModule([]byte{opLoop, 0x40, opBr, 0, opEnd}, nil)
}

// emptyModule is the smallest valid module: no _start, no output.
func emptyModule() []byte { return []byte("\x00asm\x01\x00\x00\x00") }
