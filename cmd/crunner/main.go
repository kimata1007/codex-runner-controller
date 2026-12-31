package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{
		Use:          "crunner",
		Short:        "Command-line tools for Codex Runner",
		SilenceUsage: true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
	}
	root.AddCommand(&cobra.Command{
		Use:   "generate-secret",
		Short: "Generate a random Base64-encoded secret",
		Example: `  # Generate separate values for api-token and agent-token.
  api_token=$(crunner generate-secret)
  agent_token=$(crunner generate-secret)`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var secret [32]byte
			rand.Read(secret[:])
			_, err := fmt.Fprintln(cmd.OutOrStdout(), base64.StdEncoding.EncodeToString(secret[:]))
			return err
		},
	})
	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}
