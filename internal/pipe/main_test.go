package pipe

import (
	"testing"

	"github.com/extsoft/elegant-git/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m, testenv.Shards(8))
}
