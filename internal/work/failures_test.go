package work

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Whoever looks at the numbers must be able to tell a bad design from a broken converter.
func TestFailures(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(r request) answer {
		if r.Main == "Bad.FCStd" {
			return answer{Reason: "failed"}
		}
		return answer{data: triangle()}
	}
	f.write(f.ann, "Bad.FCStd", saved("1"))
	f.write(f.ann, "Jar.FCStd", saved("2"))
	f.index(f.ann)
	stop := f.start()
	f.idle()
	assert.Equal(t, Failures{Designs: 1}, f.Failures())

	f.Retry(f.file(f.ann, "Bad.FCStd"))
	f.eventually("failed again", func() bool { return f.Failures() == Failures{Designs: 2} })
	stop()

	// What the cache has from before is no new failure.
	f.restart()
	f.c.down = errors.New("no socket")
	f.write(f.ann, "Hook.FCStd", saved("3"))
	f.index(f.ann)
	f.start()
	f.eventually("no converter", func() bool { return f.Failures().Connections >= 2 })
	assert.Zero(t, f.Failures().Designs)
}
