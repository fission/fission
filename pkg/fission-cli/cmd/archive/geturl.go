// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package archive

import (
	"context"
	"fmt"
	"net/url"
	"os"

	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	pkgutil "github.com/fission/fission/pkg/fission-cli/cmd/package/util"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
	storagesvcClient "github.com/fission/fission/pkg/storagesvc/client"
)

type GetURLSubCommand struct {
	cmd.CommandActioner
}

func GetURL(input cli.Input) error {
	return (&GetURLSubCommand{}).do(input)
}

func (opts *GetURLSubCommand) do(input cli.Input) error {

	archiveID := input.String(flagkey.ArchiveID)

	serverURL, err := util.GetStorageURL(input.Context(), opts.Client())
	if err != nil {
		return err
	}

	address, err := archiveURL(input.Context(), opts.Client(), archiveID, serverURL)
	if err != nil {
		return err
	}
	fmt.Printf("URL: %s", address)
	return nil
}

// Preserve an operator-supplied URL for human use. A temporary port
// forward stops working as soon as this process exits.
func archiveURL(ctx context.Context, client cmd.Client, id string, server *url.URL) (string, error) {
	if os.Getenv("FISSION_STORAGESVC_URL") == "" {
		return pkgutil.GetArchiveURL(ctx, client, id, server)
	}
	if err := pkgutil.CheckArchive(ctx, client, id, server); err != nil {
		return "", err
	}
	return storagesvcClient.MakeClient(server.String(), nil).GetUrl(id), nil
}
