package provider

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// walkSchemaItem calls report with the path and description of an attribute or
// block, then does the same for everything nested inside it. Nested attributes
// and blocks expose their children through GetNestedObject and GetAttributes.
func walkSchemaItem(path string, item any, report func(path, description string)) {
	if d, ok := item.(interface{ GetMarkdownDescription() string }); ok {
		report(path, d.GetMarkdownDescription())
	}
	nested := reflect.ValueOf(item).MethodByName("GetNestedObject")
	if !nested.IsValid() {
		return
	}
	obj := nested.Call(nil)[0]
	if d := obj.MethodByName("GetMarkdownDescription"); d.IsValid() {
		report(path, d.Call(nil)[0].String())
	}
	if attrs := obj.MethodByName("GetAttributes"); attrs.IsValid() {
		walkSchemaMap(path, attrs.Call(nil)[0], report)
	}
	if blocks := obj.MethodByName("GetBlocks"); blocks.IsValid() {
		walkSchemaMap(path, blocks.Call(nil)[0], report)
	}
}

func walkSchemaMap(prefix string, m reflect.Value, report func(path, description string)) {
	for _, key := range m.MapKeys() {
		walkSchemaItem(prefix+"."+key.String(), m.MapIndex(key).Interface(), report)
	}
}

// Platform customers see projects. The word "tenant" must not appear in any
// attribute name or description of a Platform resource or data source, however
// deeply the attribute is nested.
func TestPlatformSchemasSayProject(t *testing.T) {
	ctx := context.Background()
	check := func(typeName, desc string, attrs, blocks any) {
		says := func(s string) bool { return strings.Contains(strings.ToLower(s), "tenant") }
		if says(typeName) || says(desc) {
			t.Errorf("%s: type or description says tenant", typeName)
		}
		report := func(path, description string) {
			if says(path) || says(description) {
				t.Errorf("%s%s says tenant", typeName, path)
			}
		}
		walkSchemaMap("", reflect.ValueOf(attrs), report)
		walkSchemaMap("", reflect.ValueOf(blocks), report)
	}

	for _, newResource := range gateAll(platformProduct, gateResource, platformResources()) {
		r := newResource()
		var meta resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
		var sch resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &sch)
		check(meta.TypeName, sch.Schema.MarkdownDescription, sch.Schema.Attributes, sch.Schema.Blocks)
	}
	for _, newDataSource := range gateAll(platformProduct, gateDataSource, platformDataSources()) {
		d := newDataSource()
		var meta datasource.MetadataResponse
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
		var sch datasource.SchemaResponse
		d.Schema(ctx, datasource.SchemaRequest{}, &sch)
		check(meta.TypeName, sch.Schema.MarkdownDescription, sch.Schema.Attributes, sch.Schema.Blocks)
	}
	for _, newEphemeral := range (&skycloakProvider{}).EphemeralResources(ctx) {
		e := newEphemeral()
		var meta ephemeral.MetadataResponse
		e.Metadata(ctx, ephemeral.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
		var sch ephemeral.SchemaResponse
		e.Schema(ctx, ephemeral.SchemaRequest{}, &sch)
		check(meta.TypeName, sch.Schema.MarkdownDescription, sch.Schema.Attributes, sch.Schema.Blocks)
	}
}
