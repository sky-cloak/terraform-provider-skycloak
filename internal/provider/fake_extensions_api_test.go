package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// extensionRoutes serves the custom extension catalog and the extensions of
// each cluster. It follows the API where the tests depend on it: a scan is
// ready by the first read after an upload or a publish, each version is
// accepted once, and an uninstalled extension stays listed for one more read,
// as it does while the cluster rolls out, and cannot be deleted until then.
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
	f.mux.HandleFunc("GET /extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		if extension, ok := f.objects[r.URL.Path]; ok {
			extension["scan_status"] = "ready"
		}
		f.get(w, r)
	})
	f.mux.HandleFunc("PATCH /extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		extension, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(extension, fakeBody(r))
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

	f.mux.HandleFunc("POST /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		id, _ := fakeBody(r)["extension_id"].(string)
		extension, ok := f.objects["/extensions/"+id]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		if extension["scan_status"] != "ready" {
			fakeProblem(w, http.StatusConflict, "Extension is not ready")
			return
		}
		installed := fakeObject{
			"extension_id": id, "extension_name": extension["name"], "extension_source": "custom",
			"installed_version": extension["version"], "available_version": extension["version"],
			"status": "active", "upgrade_available": false, "installed_at": fakeNow(), "parameters": fakeObject{},
		}
		f.put(r.URL.Path+"/"+id, installed)
		fakeJSON(w, http.StatusAccepted, installed)
	})
	f.mux.HandleFunc("GET /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		installed := f.list(r.URL.Path)
		fakeJSON(w, http.StatusOK, installed)
		for _, extension := range installed {
			if extension["status"] == "removed" {
				f.remove(r.URL.Path + "/" + extension["extension_id"].(string))
			}
		}
	})
	f.mux.HandleFunc("DELETE /clusters/{cluster}/extensions/{extension}", func(w http.ResponseWriter, r *http.Request) {
		installed, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		installed["status"] = "removed"
		fakeJSON(w, http.StatusAccepted, installed)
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
