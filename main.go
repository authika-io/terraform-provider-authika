// Command terraform-provider-authika serves the Authika Terraform provider.
package main

import (
	"context"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/authika-io/terraform-provider-authika/internal/provider"
)

// version is replaced at build time.
var version = "dev"

func main() {
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: provider.Address,
	})
	if err != nil {
		log.Fatal(err)
	}
}
