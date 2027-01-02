package modulecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// module describes the small ELF file buildELF writes.
type module struct {
	class   elf.Class
	typ     elf.Type
	machine elf.Machine
	osabi   elf.OSABI
	symbol  string
	section uint16 // 0 means the symbol is only imported
	size    int    // pads the file to this size
}

func goodModule() module {
	return module{elf.ELFCLASS64, elf.ET_DYN, elf.EM_X86_64, elf.ELFOSABI_NONE, initSymbol, 1, 0}
}

func buildELF(m module) []byte {
	le := binary.LittleEndian
	strtab := append([]byte("\x00"+m.symbol), 0)
	var syms bytes.Buffer
	_ = binary.Write(&syms, le, elf.Sym64{})
	_ = binary.Write(&syms, le, elf.Sym64{Name: 1, Info: byte(elf.STB_GLOBAL)<<4 | byte(elf.STT_FUNC), Shndx: m.section})

	const headerSize, sectionSize = 64, 64
	symOff := uint64(headerSize)
	strOff := symOff + uint64(syms.Len())
	shOff := strOff + uint64(len(strtab))

	h := elf.Header64{Type: uint16(m.typ), Machine: uint16(m.machine), Shoff: shOff, Shentsize: sectionSize, Shnum: 3}
	copy(h.Ident[:], elf.ELFMAG)
	h.Ident[elf.EI_CLASS], h.Ident[elf.EI_DATA], h.Ident[elf.EI_OSABI] = byte(m.class), byte(elf.ELFDATA2LSB), byte(m.osabi)

	var out bytes.Buffer
	_ = binary.Write(&out, le, h)
	out.Write(syms.Bytes())
	out.Write(strtab)
	_ = binary.Write(&out, le, []elf.Section64{
		{},
		{Type: uint32(elf.SHT_DYNSYM), Off: symOff, Size: uint64(syms.Len()), Link: 2, Entsize: 24},
		{Type: uint32(elf.SHT_STRTAB), Off: strOff, Size: uint64(len(strtab))},
	})
	if pad := m.size - out.Len(); pad > 0 {
		out.Write(make([]byte, pad))
	}
	return out.Bytes()
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func testChecker() *Checker {
	c := New()
	c.refused = func(netip.Addr) bool { return false }
	return c
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL + "/filter.so"
}

func serveFile(t *testing.T, b []byte) string {
	return serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b) })
}

func TestCheck_AcceptsModules(t *testing.T) {
	for machine, arch := range map[elf.Machine]string{elf.EM_X86_64: "amd64", elf.EM_AARCH64: "arm64", elf.EM_RISCV: "EM_RISCV"} {
		for _, osabi := range []elf.OSABI{elf.ELFOSABI_NONE, elf.ELFOSABI_LINUX} {
			m := goodModule()
			m.machine, m.osabi = machine, osabi
			b := buildELF(m)
			got, err := testChecker().Check(context.Background(), serveFile(t, b), sum(b))
			require.NoError(t, err)
			assert.Equal(t, Result{SizeBytes: int64(len(b)), Arch: arch}, got)
		}
	}
}

func TestCheck_Rejects(t *testing.T) {
	with := func(f func(*module)) []byte { m := goodModule(); f(&m); return buildELF(m) }
	const notModule = "isn't a 64-bit Linux shared library"
	for name, tc := range map[string]struct {
		file []byte
		want string
	}{
		"web page":           {[]byte("<html>secret</html>"), notModule},
		"empty":              {nil, notModule},
		"only the magic":     {[]byte(elf.ELFMAG), notModule},
		"32-bit":             {with(func(m *module) { m.class = elf.ELFCLASS32 }), notModule},
		"executable":         {with(func(m *module) { m.typ = elf.ET_EXEC }), notModule},
		"other system":       {with(func(m *module) { m.osabi = elf.ELFOSABI_FREEBSD }), notModule},
		"other library":      {with(func(m *module) { m.symbol = "deflate" }), "isn't an Envoy dynamic module"},
		"longer symbol name": {with(func(m *module) { m.symbol = initSymbol + "_v2" }), "isn't an Envoy dynamic module"},
		"only imports it":    {with(func(m *module) { m.section = 0 }), "isn't an Envoy dynamic module"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := testChecker().Check(context.Background(), serveFile(t, tc.file), sum(tc.file))
			require.ErrorIs(t, err, ErrRejected)
			assert.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestCheck_WrongChecksum(t *testing.T) {
	b := buildELF(goodModule())
	_, err := testChecker().Check(context.Background(), serveFile(t, b), strings.Repeat("0", 64))
	require.ErrorIs(t, err, ErrRejected)
	assert.ErrorContains(t, err, sum(b), "so the user can compare it")
}

// The checksum of a page that isn't a module would say something about
// whatever the backend can reach.
func TestCheck_KeepsOtherChecksumsToItself(t *testing.T) {
	page := []byte("token=1")
	_, err := testChecker().Check(context.Background(), serveFile(t, page), strings.Repeat("0", 64))
	require.ErrorIs(t, err, ErrRejected)
	assert.NotContains(t, err.Error(), sum(page))
}

func TestCheck_Size(t *testing.T) {
	m := goodModule()
	m.size = maxSize
	atLimit := buildELF(m)
	got, err := testChecker().Check(context.Background(), serveFile(t, atLimit), sum(atLimit))
	require.NoError(t, err)
	assert.EqualValues(t, 33554432, got.SizeBytes)

	over := append(atLimit, 0)
	for name, chunked := range map[string]bool{"with Content-Length": false, "without": true} {
		t.Run(name, func(t *testing.T) {
			url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				if chunked {
					w.(http.Flusher).Flush()
				} else {
					w.Header().Set("Content-Length", "33554433")
				}
				_, _ = w.Write(over)
			})
			_, err := testChecker().Check(context.Background(), url, sum(over))
			require.ErrorIs(t, err, ErrRejected)
			assert.ErrorContains(t, err, "larger than 32 MiB")
		})
	}
}

func TestCheck_RefusesRedirects(t *testing.T) {
	followed := false
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed = true
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	})
	_, err := testChecker().Check(context.Background(), url, "")
	require.ErrorIs(t, err, ErrRejected)
	assert.ErrorContains(t, err, "redirect")
	assert.ErrorContains(t, err, "GitHub")
	assert.False(t, followed)
}

// Gateway pods may reach a URL that the backend can't, so these only warn.
func TestCheck_WarnsWhenItCannotDownload(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, tc := range map[string]struct{ url, want string }{
		"not found": {serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "secret", http.StatusNotFound) }), "HTTP 404"},
		"refused":   {closed.URL, "couldn't reach"},
		"cut off": {serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("secret"))
		}), "couldn't reach"},
		"too slow": {serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }), "took too long"},
	} {
		t.Run(name, func(t *testing.T) {
			c := testChecker()
			c.timeout = 300 * time.Millisecond
			got, err := c.Check(context.Background(), tc.url, "")
			require.NoError(t, err)
			assert.Contains(t, got.Warning, tc.want)
			assert.NotContains(t, got.Warning, "secret")
			assert.Zero(t, got.SizeBytes)
		})
	}
}

func TestCheck_ReadsTheFileAsEnvoyGetsIt(t *testing.T) {
	b := buildELF(goodModule())
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Accept-Encoding"))
		_, _ = w.Write(b)
	})
	_, err := testChecker().Check(context.Background(), url, sum(b))
	require.NoError(t, err)
}

func TestCheck_RefusesLocalAddresses(t *testing.T) {
	reached := false
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer s.Close()
	port := s.URL[strings.LastIndex(s.URL, ":"):]
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]", "0.0.0.0", "[::ffff:127.0.0.1]", "169.254.169.254"} {
		_, err := New().Check(context.Background(), "http://"+host+port+"/f.so", "")
		require.ErrorIs(t, err, ErrRejected, host)
		assert.ErrorContains(t, err, "address", host)
	}
	assert.False(t, reached)
}

func TestRefusedAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "127.9.9.9": true, "::1": true, "0.0.0.0": true, "::": true,
		"169.254.169.254": true, "fe80::1": true, "fe80::1%eth0": true, "::ffff:127.0.0.1": true, "::ffff:169.254.169.254": true,
		"64:ff9b::a9fe:a9fe": true, "100.100.100.200": true, "fd00:ec2::254": true, "fd20:ce::254": true, "168.63.129.16": true, "224.0.0.1": true, "ff02::1": true,
		"10.0.0.5": false, "172.16.1.1": false, "192.168.1.1": false, "fd12::1": false, "8.8.8.8": false, "64:ff9b::808:808": false,
	} {
		assert.Equal(t, want, refusedAddress(netip.MustParseAddr(addr)), addr)
	}
}

func TestCheck_TwoAtATime(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 3)
	url := serve(t, func(http.ResponseWriter, *http.Request) { started <- struct{}{}; <-release })
	c := testChecker()
	done := make(chan struct{}, 2)
	for range 2 {
		go func() { _, _ = c.Check(context.Background(), url, ""); done <- struct{}{} }()
	}
	<-started
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got, err := c.Check(ctx, url, "")
	require.NoError(t, err)
	assert.Contains(t, got.Warning, "took too long")
	assert.Empty(t, started, "the third check never connected")
	close(release)
	<-done
	<-done
}

// The file comes from an unknown server. Reading it must neither crash nor
// take long, whatever its tables claim.
func FuzzInspect(f *testing.F) {
	f.Add(buildELF(goodModule()))
	f.Add([]byte(elf.ELFMAG))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = inspect(b) })
}

func TestInspect_HugeTables(t *testing.T) {
	// Many sections and symbols that all point at one long name.
	b := buildELF(goodModule())
	le := binary.LittleEndian
	shoff := le.Uint64(b[40:])
	le.PutUint16(b[60:], 0xffff)                // e_shnum
	le.PutUint64(b[shoff+64+32:], 24*1_000_000) // dynsym sh_size
	b = append(b, bytes.Repeat([]byte{1}, 30<<20)...)
	start := time.Now()
	_, _ = inspect(b)
	assert.Less(t, time.Since(start), 2*time.Second)
}
