package archive

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCleanArchivePath(t *testing.T) {
	assert.Empty(t, cleanArchivePath(""))
	assert.Empty(t, cleanArchivePath("."))
	assert.Empty(t, cleanArchivePath("/"))
	assert.Empty(t, cleanArchivePath("./"))
	assert.Empty(t, cleanArchivePath("./."))
	assert.Equal(t, "a", cleanArchivePath("/a"))
	assert.Equal(t, "a", cleanArchivePath("./a"))
	assert.Equal(t, "a", cleanArchivePath("./a/"))
}
