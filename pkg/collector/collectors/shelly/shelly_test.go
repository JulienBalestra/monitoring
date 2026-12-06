package shelly

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewShelly(t *testing.T) {
	m := parseMac("807D3A021C15")
	assert.Equal(t, "80-7d-3a-02-1c-15", m)
}
