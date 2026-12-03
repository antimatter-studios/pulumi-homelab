package homelab

import (
	"context"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

var seedSecretFields = map[string][]string{
	"homelab:index:ManagedFile":     {"content", "digest"},
	"homelab:index:SystemdUserUnit": {"unit"},
	"homelab:index:OfficialInstall": {"installer"},
	"homelab:index:Archive":         {"url", "healthCommand", "versionCommand"},
}

func markSeedSecrets(props property.Map, keys []string) property.Map {
	for _, key := range keys {
		if value, ok := props.GetOk(key); ok {
			props = props.Set(key, value.WithSecret(true))
		}
	}
	return props
}

func seedPolicy(props property.Map) bool {
	value, ok := props.GetOk("createOnly")
	return ok && value.IsBool() && value.AsBool()
}

// Keep payloads out of Pulumi's own detailed diff in addition to the provider's
// diagnostics. Leave secret marking on legacy resources as their callers set it.
func protectSeedInputs(prov p.Provider) p.Provider {
	check := prov.Check
	prov.Check = func(ctx context.Context, req p.CheckRequest) (p.CheckResponse, error) {
		resp, err := check(ctx, req)
		if err == nil && seedPolicy(resp.Inputs) {
			resp.Inputs = markSeedSecrets(resp.Inputs, seedSecretFields[string(req.Urn.Type())])
		}
		return resp, err
	}
	read := prov.Read
	prov.Read = func(ctx context.Context, req p.ReadRequest) (p.ReadResponse, error) {
		resp, err := read(ctx, req)
		if err == nil && seedPolicy(resp.Properties) {
			fields := seedSecretFields[string(req.Urn.Type())]
			resp.Inputs = markSeedSecrets(resp.Inputs, fields)
			resp.Properties = markSeedSecrets(resp.Properties, fields)
		}
		return resp, err
	}
	return prov
}
