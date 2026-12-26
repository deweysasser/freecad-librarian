package program

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/alecthomas/kong"
)

var errBlank = errors.New("is blank; give it a value or leave it out")

// NotBlank is a setting, such as an address, that is refused if it is given but blank.
type NotBlank string

// Decode is for kong.
func (n *NotBlank) Decode(ctx *kong.DecodeContext) error {
	s, use, err := popGiven(ctx, n)
	if use {
		*n = NotBlank(s)
	}
	return err
}

// Dir is a setting for a folder that must exist. Kong's own existingdir takes a blank one, as
// from FCL_DATA="", for the current directory.
type Dir string

// Decode is for kong.
func (d *Dir) Decode(ctx *kong.DecodeContext) error {
	s, use, err := popGiven(ctx, d)
	if !use {
		return err
	}
	s = kong.ExpandPath(s)
	info, err := os.Stat(s)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a folder", s)
	}
	*d = Dir(s)
	return nil
}

// popGiven takes the next value, which must not be blank. It is not for use, and may be anything,
// if it belongs to a command that does not run, or comes from the environment beside a flag.
func popGiven(ctx *kong.DecodeContext, to any) (s string, use bool, err error) {
	if err := ctx.Scan.PopValueInto("string", &s); err != nil {
		return "", false, err
	}
	// Kong decodes a variable into the setting itself, after a flag into a place of its own.
	variable := ctx.Value.Target.Addr().Interface() == to
	if !ctx.Value.Active || variable && ctx.Value.Set {
		return "", false, nil
	}
	if strings.TrimSpace(s) == "" {
		return "", false, errBlank
	}
	return s, true, nil
}

// blankIsUnset makes kong ignore blank variables, except for settings that refuse them: NotBlank,
// Dir and pointers.
func blankIsUnset(k *kong.Kong) error {
	return kong.Visit(k.Model, func(n kong.Visitable, next kong.Next) error {
		f, ok := n.(*kong.Flag)
		if !ok || f.Target.Kind() == reflect.Pointer {
			return next(nil)
		}
		switch f.Target.Interface().(type) {
		case NotBlank, Dir:
			return next(nil)
		}
		for _, name := range f.Tag.Envs {
			if v, given := os.LookupEnv(name); given && strings.TrimSpace(v) == "" {
				f.Envs, f.Tag.Envs = nil, nil
				break
			}
		}
		return next(nil)
	})
}

// given is a setting without the blanks around it, so that a blank one is as if left out.
func given(s string) string { return strings.TrimSpace(s) }
