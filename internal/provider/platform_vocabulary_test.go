package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Platform customers see projects. The word "tenant" must not appear in any
// attribute name or description of a Platform resource or data source.
func TestPlatformSchemasSayProject(t *testing.T) {
	ctx := context.Background()
	check := func(typeName string, attrs map[string]interface{ GetMarkdownDescription() string }, desc string) {
		if strings.Contains(strings.ToLower(typeName+" "+desc), "tenant") {
			t.Errorf("%s: type or description says tenant", typeName)
		}
		for name, a := range attrs {
			if strings.Contains(strings.ToLower(name+" "+a.GetMarkdownDescription()), "tenant") {
				t.Errorf("%s.%s says tenant", typeName, name)
			}
		}
	}

	for _, newResource := range gateAll(platformProduct, gateResource, platformResources()) {
		r := newResource()
		var meta resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
		var sch resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &sch)
		attrs := map[string]interface{ GetMarkdownDescription() string }{}
		for name, a := range sch.Schema.Attributes {
			attrs[name] = a
		}
		check(meta.TypeName, attrs, sch.Schema.MarkdownDescription)
	}
	for _, newDataSource := range gateAll(platformProduct, gateDataSource, platformDataSources()) {
		d := newDataSource()
		var meta datasource.MetadataResponse
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
		var sch datasource.SchemaResponse
		d.Schema(ctx, datasource.SchemaRequest{}, &sch)
		attrs := map[string]interface{ GetMarkdownDescription() string }{}
		for name, a := range sch.Schema.Attributes {
			attrs[name] = a
		}
		check(meta.TypeName, attrs, sch.Schema.MarkdownDescription)
	}
}
