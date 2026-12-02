//go:build !unix

package chatgptauth

import "github.com/costa/polypod/internal/securestorage"

func newAccountStorage(path string) securestorage.SecureStorage {
	return securestorage.NewFileStorage(path, "")
}
