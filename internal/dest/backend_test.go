package dest

import "testing"

func TestBackendRender(t *testing.T) {
	cases := []struct {
		name, uri, key, want string
	}{
		{
			name: "s3 locks without dynamodb",
			uri:  "s3://acme-tf/tfc/?region=eu-west-1",
			key:  "tfc/prod-network/terraform.tfstate",
			want: `terraform {
  backend "s3" {
    bucket       = "acme-tf"
    key          = "tfc/prod-network/terraform.tfstate"
    region       = "eu-west-1"
    use_lockfile = true
  }
}`,
		},
		{
			// The gcs backend takes the prefix and appends the workspace name.
			name: "gcs takes a prefix, not a key",
			uri:  "gs://acme-tf/tfc",
			key:  "tfc/prod-network/default.tfstate",
			want: `terraform {
  backend "gcs" {
    bucket = "acme-tf"
    prefix = "tfc/prod-network"
  }
}`,
		},
		{
			name: "azurerm",
			uri:  "azblob://states/tfc?storage_account=acmestates",
			key:  "tfc/prod-network/terraform.tfstate",
			want: `terraform {
  backend "azurerm" {
    storage_account_name = "acmestates"
    container_name       = "states"
    key                  = "tfc/prod-network/terraform.tfstate"
    use_azuread_auth     = true
  }
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AWS_REGION", "")
			t.Setenv("AWS_DEFAULT_REGION", "")
			t.Setenv("AZURE_STORAGE_ACCOUNT", "")
			d, err := Parse(tc.uri)
			if err != nil {
				t.Fatal(err)
			}
			if got := d.Backend(tc.key).RenderTerraform(); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

// An attribute the URI does not supply is left out rather than written wrong:
// both backends read it from the environment too.
func TestBackendOmitsUnknownRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	d, err := Parse("s3://acme-tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range d.Backend("k").Attrs {
		if a.Name == "region" {
			t.Fatal("region written with no region configured")
		}
	}
	t.Setenv("AWS_REGION", "us-east-1")
	var found string
	for _, a := range d.Backend("k").Attrs {
		if a.Name == "region" {
			found = a.Value.AsString()
		}
	}
	if found != "us-east-1" {
		t.Errorf("region from env = %q", found)
	}
}

func TestBackendIdent(t *testing.T) {
	d, _ := Parse("s3://acme-tf/tfc/?region=eu-west-1")
	id := d.Backend("tfc/prod/terraform.tfstate").Ident()
	if id["bucket"] != "acme-tf" || id["key"] != "tfc/prod/terraform.tfstate" {
		t.Errorf("ident = %v", id)
	}
	if _, ok := id["region"]; ok {
		t.Error("region is not an identity attribute")
	}
	g, _ := Parse("gs://acme-tf/tfc")
	if got := g.Backend("tfc/prod/default.tfstate").Ident()["prefix"]; got != "tfc/prod" {
		t.Errorf("gcs ident prefix = %q", got)
	}
}
