package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// extensionRoutes serves the custom extension catalog and the extensions of
// each cluster. It follows the API where the tests depend on it: each version
// is accepted once, a scan finishes after the first read that reports it, an
// upgrade leaves the install `active` and changes its installed version a read
// later, while an install and a removal finish on a later read. An extension
// cannot be deleted while a cluster still lists it.
func (f *fakeAPI) extensionRoutes() {
	f.mux.HandleFunc("POST /extensions", func(w http.ResponseWriter, r *http.Request) {
		meta, jar, err := fakeExtensionUpload(r)
		if err != nil {
			fakeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		id := uuid.NewString()
		extension := fakeObject{
			"id": id, "source": "custom", "previous_versions": []fakeObject{},
			"keycloak_versions": []any{meta["keycloak_version"]}, "parameters": []any{}, "parameter_type": "env",
			"created_at": fakeNow(), "updated_at": fakeNow(), "uploaded_at": fakeNow(),
			"file_size_bytes": jar.size, "original_jar_name": jar.name, "scan_status": "scanning",
		}
		for _, key := range []string{"name", "version", "description", "parameter_type"} {
			if v, ok := meta[key]; ok {
				extension[key] = v
			}
		}
		f.put("/extensions/"+id, extension)
		fakeJSON(w, http.StatusCreated, extension)
	})
	f.mux.HandleFunc("GET /extensions", f.listHandler)
	// A scan finishes after the first read that reports it.
	f.mux.HandleFunc("GET /extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		f.get(w, r)
		if extension, ok := f.objects[r.URL.Path]; ok {
			extension["scan_status"] = "ready"
		}
	})
	f.mux.HandleFunc("PATCH /extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		extension, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(extension, fakeBody(r))
		extension["updated_at"] = fakeNow()
		fakeJSON(w, http.StatusOK, extension)
	})
	f.mux.HandleFunc("DELETE /extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		for path := range f.objects {
			if strings.HasPrefix(path, "/clusters/") && strings.HasSuffix(path, "/extensions/"+r.PathValue("extension")) {
				fakeProblem(w, http.StatusConflict, "Extension is installed on a cluster")
				return
			}
		}
		f.delete(w, r)
	})
	f.mux.HandleFunc("POST /extensions/{extension}/versions", func(w http.ResponseWriter, r *http.Request) {
		extension, ok := f.objects["/extensions/"+r.PathValue("extension")]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		meta, jar, err := fakeExtensionUpload(r)
		if err != nil {
			fakeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		previous := extension["previous_versions"].([]fakeObject)
		used := func(v fakeObject) bool { return v["version"] == meta["version"] }
		if meta["version"] == extension["version"] || slices.ContainsFunc(previous, used) {
			fakeProblem(w, http.StatusUnprocessableEntity, "Version already used")
			return
		}
		extension["previous_versions"] = append(previous, fakeObject{"version": extension["version"], "created_at": fakeNow()})
		merge(extension, fakeObject{
			"version": meta["version"], "updated_at": fakeNow(),
			"file_size_bytes": jar.size, "original_jar_name": jar.name, "scan_status": "scanning",
		})
		fakeJSON(w, http.StatusOK, extension)
	})

	installPath := func(r *http.Request, extensionID any) string {
		return fmt.Sprintf("/clusters/%s/extensions/%s", r.PathValue("cluster"), extensionID)
	}
	// ready reports whether the extension's scan allows installing it.
	ready := func(extensionID any) bool {
		extension, ok := f.objects[fmt.Sprintf("/extensions/%s", extensionID)]
		return !ok || extension["scan_status"] == "ready"
	}
	// view is the install as the API reports it, without the fake's own fields.
	view := func(install fakeObject) fakeObject {
		out := maps.Clone(install)
		delete(out, "next_version")
		if extension, ok := f.objects[fmt.Sprintf("/extensions/%s", out["extension_id"])]; ok {
			out["available_version"] = extension["version"]
		}
		out["upgrade_available"] = out["status"] == "active" && out["available_version"] != out["installed_version"]
		return out
	}
	f.mux.HandleFunc("GET /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		out := []fakeObject{}
		for _, install := range f.list(r.URL.Path) {
			out = append(out, view(install))
			path := installPath(r, install["extension_id"])
			switch {
			case install["status"] == "removing":
				f.remove(path)
			case install["status"] == "installing":
				install["status"] = "active"
			case install["next_version"] != nil:
				install["installed_version"] = install["next_version"]
				delete(install, "next_version")
			}
		}
		fakeJSON(w, http.StatusOK, out)
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		id := fakeBody(r)["extension_id"]
		install := fakeObject{
			"extension_id": id, "extension_name": "Fake extension", "extension_source": "platform",
			"status": "installing", "installed_version": "1.0.0", "available_version": "1.0.0",
			"parameters": fakeObject{}, "installed_at": fakeNow(), "last_status_change_at": nil,
		}
		if extension, ok := f.objects[fmt.Sprintf("/extensions/%s", id)]; ok {
			install["extension_name"], install["extension_source"] = extension["name"], "custom"
			install["installed_version"] = extension["version"]
		} else if id != fakeExtensionID {
			fakeProblem(w, http.StatusNotFound, "Extension not found")
			return
		}
		if existing, ok := f.objects[installPath(r, id)]; (ok && existing["status"] != "removing") || !ready(id) {
			fakeProblem(w, http.StatusConflict, "Extension cannot be installed")
			return
		}
		f.put(installPath(r, id), install)
		fakeJSON(w, http.StatusAccepted, view(install))
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/extensions/{id}/upgrade", func(w http.ResponseWriter, r *http.Request) {
		install, ok := f.objects[installPath(r, r.PathValue("id"))]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		current := view(install)
		if current["upgrade_available"] != true || !ready(r.PathValue("id")) {
			fakeProblem(w, http.StatusConflict, "Extension cannot be upgraded")
			return
		}
		install["next_version"] = current["available_version"]
		fakeJSON(w, http.StatusAccepted, current)
	})
	f.mux.HandleFunc("DELETE /clusters/{cluster}/extensions/{id}", func(w http.ResponseWriter, r *http.Request) {
		install, ok := f.objects[installPath(r, r.PathValue("id"))]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		install["status"] = "removing"
		fakeJSON(w, http.StatusAccepted, view(install))
	})
}

type fakeJar struct {
	name string
	size int64
}

// fakeExtensionUpload reads the metadata and JAR parts of an upload.
func fakeExtensionUpload(r *http.Request) (fakeObject, fakeJar, error) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return nil, fakeJar{}, err
	}
	meta := fakeObject{}
	if err := json.NewDecoder(strings.NewReader(r.FormValue("metadata"))).Decode(&meta); err != nil && err != io.EOF {
		return nil, fakeJar{}, err
	}
	file, header, err := r.FormFile("jar")
	if err != nil {
		return nil, fakeJar{}, err
	}
	_ = file.Close()
	return meta, fakeJar{name: header.Filename, size: header.Size}, nil
}
