//go:build !unix && !windows

package index

import (
	"os"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func mapFileReadOnly(path string) ([]byte, func() error, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "read index segment", err)
	}
	return data, nil, nil
}
