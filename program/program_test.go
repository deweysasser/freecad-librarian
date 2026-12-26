package program

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/zenizh/go-capturer"
)

func TestOptions_Run(t *testing.T) {
	var program Options

	exitValue := -1
	exitFunc = func(x int) {
		exitValue = x
	}
	defer func() { exitFunc = os.Exit }()

	out := capturer.CaptureStdout(func() {
		// The version is shown while parsing. The real program has exited before the error for the missing command.
		_, _ = program.Parse([]string{"--version"})
	})

	assert.Equal(t, exitValue, 0)
	assert.Equal(t, "unknown\n", out)
}
