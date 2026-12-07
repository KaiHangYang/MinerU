package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"mineru-cli/internal/backend"
	"mineru-cli/internal/config"
)

var releaseGPUCmd = &cobra.Command{
	Use:   "release-gpu",
	Short: "Release GPU memory on a self-hosted MinerU server",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		be, err := config.Resolve(flags)
		if err != nil {
			return err
		}
		local, ok := be.(*backend.LocalBackend)
		if !ok {
			return fmt.Errorf("release-gpu requires a self-hosted server; select --backend local and set --api-url")
		}
		if err := local.ReleaseGPU(cmd.Context()); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "GPU memory released.")
		return nil
	},
}

func init() {
	rootCmd.AddCommand(releaseGPUCmd)
}
