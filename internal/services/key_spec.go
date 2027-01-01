package services

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	keyAlgorithmRSA   = "RSA"
	keyAlgorithmECDSA = "ECDSA"
	keyAlgorithmMLDSA = "MLDSA"
	// keyAlgorithmEd25519 is only ever read from a caller's CSR; FastGateway
	// never generates such a key, so resolveKeySpec doesn't accept it.
	keyAlgorithmEd25519 = "Ed25519"
)

// ErrInvalidKeySpec matches (errors.Is) every key spec error.
var ErrInvalidKeySpec = errors.New("invalid key spec")

// keySpecError carries the caller-facing message while still matching
// ErrInvalidKeySpec; wrapping with %w would change the text.
type keySpecError string

func (e keySpecError) Error() string { return string(e) }

func (e keySpecError) Is(target error) bool { return target == ErrInvalidKeySpec }

func unsupportedKeyAlgorithm(alg string) error {
	return keySpecError(fmt.Sprintf("unsupported key algorithm %q: use RSA, ECDSA or MLDSA", alg))
}

// resolveKeySpec applies the key algorithm and size defaults for a new
// certificate (isCA selects the CA defaults) and validates the result. It is
// for create paths only: stored rows that predate validation must stay usable.
func resolveKeySpec(alg string, size int, isCA bool) (string, int, error) {
	if alg == "" {
		alg = keyAlgorithmRSA
	}

	var sizes []int
	var defaultSize int
	switch alg {
	case keyAlgorithmRSA:
		sizes, defaultSize = []int{2048, 3072, 4096}, 2048
		if isCA {
			defaultSize = 4096
		}
	case keyAlgorithmECDSA:
		sizes, defaultSize = []int{256, 384, 521}, 256
	case keyAlgorithmMLDSA:
		sizes, defaultSize = []int{44, 65, 87}, 65
	default:
		return "", 0, unsupportedKeyAlgorithm(alg)
	}

	if size == 0 {
		size = defaultSize
	}
	if !slices.Contains(sizes, size) {
		list := make([]string, len(sizes))
		for i, n := range sizes {
			list[i] = strconv.Itoa(n)
		}
		return "", 0, keySpecError(fmt.Sprintf("invalid key size %d for %s: use one of %s", size, alg, strings.Join(list, ", ")))
	}
	return alg, size, nil
}
