// Modified 2026 for the fork github.com/GENOVATE-GmbH/signal-back, see CHANGELOG.md and NOTICE.

package cmd

import (
	"fmt"
	"io"
	"log"
	"os"

	"errors"
	"github.com/GENOVATE-GmbH/signal-back/types"
	"github.com/urfave/cli"
	"golang.org/x/term"
)

// AppHelp is the help template.
const AppHelp = `About:
  {{.Name}}{{if .Usage}}: {{.Usage}}{{end}}{{if .Version}}{{if not .HideVersion}}
  Version {{.Version}}{{end}}{{end}}

Usage: {{if .UsageText}}{{.UsageText}}{{else}}{{.HelpName}} COMMAND [OPTION...] {{.ArgsUsage}}{{end}}

  {{range .VisibleFlags}}{{.}}
  {{end}}{{if .VisibleCommands}}
Commands:
{{range .VisibleCommands}}  {{index .Names 0}}{{ "\t"}}{{.Usage}}
{{end}}{{end}}
`

// TODO: Work out how to display global flags here
// SubcommandHelp is the subcommand help template.
const SubcommandHelp = `Usage: {{if .UsageText}}{{.UsageText}}{{else}}{{.HelpName}} [OPTION...] {{.ArgsUsage}}{{end}}{{if .Description}}

{{.Description}}{{end}}{{if .VisibleFlags}}

  {{range .VisibleFlags}}{{.}}
  {{end}}{{end}}
`

var coreFlags = []cli.Flag{
	&cli.StringFlag{
		Name:  "password, p",
		Usage: "use `PASS` as password (or recovery key) for the backup",
	},
	&cli.StringFlag{
		Name:  "pwdfile, P",
		Usage: "read password (or recovery key) from `FILE`",
	},
	&cli.BoolFlag{
		Name:  "verbose, v",
		Usage: "enable verbose logging output",
	},
}

func setupLogging(c *cli.Context) {
	if c.Bool("verbose") {
		log.SetOutput(os.Stderr)
	} else {
		log.SetOutput(io.Discard)
	}
}

func setup(c *cli.Context) (*types.BackupFile, error) {
	setupLogging(c)

	// -- Verify

	if c.Args().Get(0) == "" {
		return nil, errors.New("must specify a Signal backup file")
	}
	if isDir(c.Args().Get(0)) {
		return nil, errors.New("this is a backup folder (newer format); only `extract` reads it")
	}

	// -- Initialise

	pass, err := readPassword(c, "Password: ")
	if err != nil {
		return nil, wrap(err, "unable to read password")
	}

	bf, err := types.NewBackupFile(c.Args().Get(0), pass)
	if err != nil {
		return nil, wrap(err, "failed to open backup file")
	}

	return bf, nil
}

func readPassword(c *cli.Context, prompt string) (string, error) {
	var pass string

	if c.String("password") != "" {
		pass = c.String("password")
	} else if c.String("pwdfile") != "" {
		bs, err := os.ReadFile(c.String("pwdfile"))
		if err != nil {
			return "", wrap(err, "unable to read file")
		}
		pass = string(bs)
	} else {
		// Read from stdin
		fmt.Fprint(os.Stderr, prompt)
		raw, err := term.ReadPassword(int(os.Stdin.Fd()))
		if err != nil {
			return "", wrap(err, "unable to read from stdin")
		}
		fmt.Fprint(os.Stderr, "\n")
		pass = string(raw)
	}
	return pass, nil
}
