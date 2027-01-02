// Package modulecheck looks at an Envoy dynamic module before it is saved. It
// downloads the file the way Envoy does and reads its headers. It never loads
// or runs the file, and never returns anything a server sent.
package modulecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const (
	maxSize       = 32 << 20 // Envoy's limit for a downloaded module
	checkTimeout  = 20 * time.Second
	maxConcurrent = 2 // each check holds the whole file in memory

	// initSymbol is the function Envoy calls first in every module.
	initSymbol = "envoy_dynamic_module_on_program_init"
)

// ErrRejected marks a file that Envoy would not run. The message says why and
// is safe to show.
var ErrRejected = errors.New("the module can't be used")

var errRefusedAddress = errors.New("refused address")

func rejected(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// Result is what is known about a file.
type Result struct {
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	Arch      string `json:"arch,omitempty"`    // "amd64", "arm64" or the ELF machine name
	Warning   string `json:"warning,omitempty"` // set when the file could not be checked
}

// Checker checks files, a few at a time.
type Checker struct {
	slots   chan struct{}
	timeout time.Duration
	refused func(netip.Addr) bool
}

// New returns a Checker.
func New() *Checker {
	return &Checker{slots: make(chan struct{}, maxConcurrent), timeout: checkTimeout, refused: refusedAddress}
}

// Check downloads the file and returns what it is. The error wraps ErrRejected
// if Envoy could not use it. A file that can't be downloaded from here only
// gives a warning: the gateway pods may be on another network.
func (c *Checker) Check(ctx context.Context, url, wantSHA256 string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return Result{Warning: warnSlow}, nil
	}

	file, warning, err := c.download(ctx, url)
	if err != nil || warning != "" {
		return Result{Warning: warning}, err
	}
	// Before the checksum: its error shows the real checksum, which is nobody's
	// business for a page that isn't a module.
	arch, err := inspect(file)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(file)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		return Result{}, rejected("the file's SHA-256 is %s, not the one you entered", got)
	}
	return Result{SizeBytes: int64(len(file)), Arch: arch}, nil
}

const (
	warnSlow        = "FastGateway couldn't check the file: the download took too long."
	warnUnreachable = "FastGateway couldn't reach the file to check it. Make sure your gateway pods can."
)

// download returns the file, or a warning if it can't be fetched from here.
func (c *Checker) download(ctx context.Context, url string) (file []byte, warning string, err error) {
	transport := &http.Transport{
		// No proxy: it would connect for us, past the address check.
		DialContext: (&net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
			// This is the address really connected to, after the name lookup.
			ap, err := netip.ParseAddrPort(address)
			if err != nil || c.refused(ap.Addr()) {
				return errRefusedAddress
			}
			return nil
		}}).DialContext,
		DisableKeepAlives:      true,
		DisableCompression:     true, // the checksum is over the bytes Envoy gets
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	failed := func(err error) ([]byte, string, error) {
		var certErr *tls.CertificateVerificationError
		switch {
		case errors.Is(err, errRefusedAddress):
			return nil, "", rejected("this address is not allowed")
		case ctx.Err() != nil:
			return nil, warnSlow, nil
		case errors.As(err, &certErr):
			return nil, "FastGateway couldn't check the file: the server's certificate isn't trusted.", nil
		}
		return nil, warnUnreachable, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", rejected("the URL is not valid")
	}
	req.Header.Set("User-Agent", "FastGateway")
	resp, err := client.Do(req)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, "", rejected("the URL redirects, and Envoy doesn't follow redirects. Use a direct link; GitHub release downloads always redirect")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Sprintf("FastGateway couldn't check the file: the server answered HTTP %d.", resp.StatusCode), nil
	case resp.ContentLength > maxSize:
		return nil, "", errTooLarge
	}
	file, err = io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return failed(err)
	}
	if len(file) > maxSize {
		return nil, "", errTooLarge
	}
	return file, "", nil
}

var (
	errTooLarge   = rejected("the file is larger than 32 MiB, the most Envoy downloads")
	errNotLibrary = rejected("the file isn't a 64-bit Linux shared library")
	errNotModule  = rejected("the file isn't an Envoy dynamic module: it doesn't export %s", initSymbol)
)

var (
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// Metadata services outside the link-local range.
	metadata = []netip.Addr{
		netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
		netip.MustParseAddr("fd00:ec2::254"),   // AWS
		netip.MustParseAddr("fd20:ce::254"),    // Google Cloud
		netip.MustParseAddr("168.63.129.16"),   // Azure
	}
)

// refusedAddress reports whether addr is the backend's own host or a cloud
// metadata service. Other private addresses are fine: that is where internal
// file servers are.
func refusedAddress(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if nat64.Contains(addr) {
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte(b[12:]))
	}
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return true
	}
	for _, m := range metadata {
		if addr == m {
			return true
		}
	}
	return false
}

// inspect returns the CPU type of an Envoy module.
//
// It reads the few fields it needs itself. debug/elf copies a name for every
// section and symbol, so a small crafted file could use up all memory.
func inspect(file []byte) (arch string, err error) {
	const (
		headerSize  = 64
		sectionSize = 64
		symbolSize  = 24
	)
	if len(file) < headerSize || string(file[:4]) != elf.ELFMAG || elf.Class(file[elf.EI_CLASS]) != elf.ELFCLASS64 {
		return "", errNotLibrary
	}
	if abi := elf.OSABI(file[elf.EI_OSABI]); abi != elf.ELFOSABI_NONE && abi != elf.ELFOSABI_LINUX {
		return "", errNotLibrary
	}
	var order binary.ByteOrder = binary.LittleEndian
	if elf.Data(file[elf.EI_DATA]) == elf.ELFDATA2MSB {
		order = binary.BigEndian
	}
	if elf.Type(order.Uint16(file[16:])) != elf.ET_DYN {
		return "", errNotLibrary
	}

	// at returns file[off:off+size], or nil if that isn't inside the file.
	at := func(off, size uint64) []byte {
		if n := uint64(len(file)); off > n || size > n-off {
			return nil
		}
		return file[off : off+size]
	}
	shoff, shnum := order.Uint64(file[40:]), uint64(order.Uint16(file[60:]))
	section := func(i uint64) []byte {
		if i >= shnum || shoff > uint64(len(file)) {
			return nil
		}
		return at(shoff+i*sectionSize, sectionSize)
	}
	content := func(s []byte) []byte { return at(order.Uint64(s[24:]), order.Uint64(s[32:])) }

	for i := range shnum {
		s := section(i)
		if s == nil {
			break
		}
		if elf.SectionType(order.Uint32(s[4:])) != elf.SHT_DYNSYM {
			continue
		}
		// A file has only one dynamic symbol table, so this is the last round.
		names := section(uint64(order.Uint32(s[40:])))
		if names == nil || !exports(content(s), content(names), order, symbolSize) {
			break
		}
		switch m := elf.Machine(order.Uint16(file[18:])); m {
		case elf.EM_X86_64:
			return "amd64", nil
		case elf.EM_AARCH64:
			return "arm64", nil
		default:
			return m.String(), nil
		}
	}
	return "", errNotModule
}

// exports reports whether the symbol table defines initSymbol.
func exports(symbols, names []byte, order binary.ByteOrder, symbolSize int) bool {
	want := []byte(initSymbol + "\x00")
	for ; len(symbols) >= symbolSize; symbols = symbols[symbolSize:] {
		name, section := uint64(order.Uint32(symbols)), order.Uint16(symbols[6:])
		if section != uint16(elf.SHN_UNDEF) && name < uint64(len(names)) && bytes.HasPrefix(names[name:], want) {
			return true
		}
	}
	return false
}
