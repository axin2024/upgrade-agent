package web

import (
	"net/http"

	"github.com/axin2024/upgrade-agent/internal/records"
)

func (a App) platformRoutes(mux *http.ServeMux) {
	service := a.Platform
	service.Store = a.Store
	const binding = root + "/estate/repositories/{repo}/github"
	const delivery = campaignItem + "/bundles/{bundle}/platform"
	mux.HandleFunc("GET "+binding, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		item, err := service.Binding(r.Context(), i, r.PathValue("repo"))
		a.result(w, item, err)
	}))
	mux.HandleFunc("PUT "+binding, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in records.PlatformBindingInput
		if !a.read(w, r, &in, 8<<10) {
			return
		}
		item, err := service.Bind(r.Context(), i, r.Header.Get("Idempotency-Key"), r.PathValue("repo"), in)
		a.result(w, item, err)
	}))
	mux.HandleFunc("POST "+binding+"/revoke", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in struct {
			Revision uint64 `json:"expected_revision"`
		}
		if !a.read(w, r, &in, 1024) {
			return
		}
		item, err := service.Revoke(r.Context(), i, r.Header.Get("Idempotency-Key"), r.PathValue("repo"), in.Revision)
		a.result(w, item, err)
	}))
	mux.HandleFunc("GET "+delivery, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		item, err := service.Delivery(r.Context(), i, r.PathValue("campaign"), r.PathValue("bundle"))
		a.result(w, item, err)
	}))
	mux.HandleFunc("GET "+delivery+"/preview", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		item, err := service.Preview(r.Context(), i, r.PathValue("campaign"), r.PathValue("bundle"))
		a.result(w, item, err)
	}))
	mux.HandleFunc("POST "+delivery+"/draft", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in struct {
			Operation string `json:"operation_id"`
		}
		if !a.read(w, r, &in, 1024) {
			return
		}
		item, err := service.Draft(r.Context(), i, r.PathValue("campaign"), r.PathValue("bundle"), in.Operation)
		a.result(w, item, err)
	}))
	for _, path := range []string{"sync", "adopt"} {
		mux.HandleFunc("POST "+delivery+"/"+path, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
			item, err := service.Sync(r.Context(), i, r.PathValue("campaign"), r.PathValue("bundle"), path == "adopt")
			a.result(w, item, err)
		}))
	}
}
