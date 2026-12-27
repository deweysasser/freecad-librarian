package program

import (
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/alecthomas/kong"
	"github.com/mattn/go-colorable"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var exitFunc = os.Exit

// Options is the structure of program options
type Options struct {
	Version versionFlag `help:"Show program version"`

	Serve          Serve          `cmd:"" help:"Run the server"`
	CheckConverter CheckConverter `cmd:"" help:"Convert a folder of designs to see whether the converter works, and compare them with a baseline if there is one"`
	RetryFailed    RetryFailed    `cmd:"" help:"Forget all failed conversions, so that the server tries them again. The server must be stopped"`
	Account        Account        `cmd:"" help:"Manage who may use the library"`

	Debug        bool   `env:"FCL_DEBUG" group:"Info" help:"Show debugging information"`
	OutputFormat string `env:"FCL_OUTPUT_FORMAT" group:"Info" enum:"auto,jsonl,terminal" default:"auto" help:"How to show program output (auto|terminal|jsonl)"`
	Quiet        bool   `env:"FCL_QUIET" group:"Info" help:"Be less verbose than usual"`
}

// versionFlag acts before kong asks for a command.
type versionFlag bool

// BeforeReset shows the version and exits
func (versionFlag) BeforeReset() error {
	fmt.Println(Version)
	exitFunc(0)
	return nil
}

// Parse calls the CLI parsing routines
func (program *Options) Parse(args []string) (*kong.Context, error) {
	parser, err := kong.New(program,
		kong.ShortUsageOnError(),
		kong.PostBuild(blankIsUnset),
		// kong.Description("Brief Program Summary"),
	)

	if err != nil {
		fmt.Println(err)
		return nil, err
	}

	return parser.Parse(args)
}

// AfterApply runs after the options are parsed but before anything runs
func (program *Options) AfterApply() error {
	program.initLogging()
	return nil
}

func (program *Options) initLogging() {
	switch {
	case program.Debug:
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
	case program.Quiet:
		zerolog.SetGlobalLevel(zerolog.WarnLevel)
	default:
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	}

	var out io.Writer = os.Stdout

	if os.Getenv("TERM") == "" && runtime.GOOS == "windows" {
		out = colorable.NewColorableStdout()
	}

	if program.OutputFormat == "terminal" ||
		(program.OutputFormat == "auto" && isTerminal(os.Stdout)) {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: out})
	} else {
		log.Logger = log.Output(out)
	}

	log.Logger.Debug().
		Str("version", Version).
		Str("program", os.Args[0]).
		Msg("Starting")
}

// isTerminal returns true if the file given points to a character device (i.e. a terminal)
func isTerminal(file *os.File) bool {
	if fileInfo, err := file.Stat(); err != nil {
		log.Err(err).Msg("Error running stat")
		return false
	} else {
		return (fileInfo.Mode() & os.ModeCharDevice) != 0
	}
}
