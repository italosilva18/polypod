//go:build !unix

package chatgptauth

import (
	"context"
	"fmt"
	"os"
)

func (m *Manager) lockE3Credentials(context.Context) (func(), error) {
	if os.Getenv("POLYPOD_EXTERNAL_JOBS") == "1" {
		return nil, fmt.Errorf("o runtime E3 requer bloqueio de credenciais Unix")
	}
	return func() {}, nil
}
