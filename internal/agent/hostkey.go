// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

// hostSigner is the key a direct-mode agent identifies itself with: the one at
// path, made there when there is none yet.
func hostSigner(path string) (ssh.Signer, error) {
	signer, err := fleetcrypto.EnsureEd25519Signer(path)
	if err != nil {
		return nil, err
	}
	if err := fleetcrypto.CheckHostKeyType(path, signer); err != nil {
		return nil, err
	}
	return signer, nil
}

// newHostKeyCommand prints the public half of the key that `serve` shows. The
// controller asks for it over the SSH connection it installs the agent with, so
// that it knows the agent before it connects to it.
func newHostKeyCommand(path *string) *cobra.Command {
	return &cobra.Command{
		Use:   "host-key",
		Short: "Print the public host key of the direct-mode listener",
		Long: "Print the public key that identifies this agent, as `fleet-agent serve` with the same\n" +
			"--host-key shows it to a controller. The key is made when there is none yet.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			signer, err := hostSigner(*path)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(ssh.MarshalAuthorizedKey(signer.PublicKey()))
			return err
		},
	}
}
