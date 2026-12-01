package web

import (
	"github.com/axin2024/upgrade-agent/internal/records"
	"net/http"
)

func (a App) databaseRoutes(mux *http.ServeMux) {
	const path = root + "/database-contracts"
	mux.HandleFunc("GET "+path, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		v, e := a.Store.DatabaseContracts(r.Context(), i)
		a.result(w, v, e)
	}))
	mux.HandleFunc("POST "+path, a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in records.DatabaseContractInput
		if !a.read(w, r, &in, 5<<20) {
			return
		}
		v, e := a.Store.CreateDatabaseContract(r.Context(), i, r.Header.Get("Idempotency-Key"), in)
		a.result(w, v, e)
	}))
	mux.HandleFunc("GET "+path+"/{id}", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		v, e := a.Store.DatabaseContract(r.Context(), i, r.PathValue("id"))
		a.result(w, v, e)
	}))
	mux.HandleFunc("GET "+path+"/{id}/backup", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		v, e := a.Store.DatabaseBackup(r.Context(), i, r.PathValue("id"))
		a.result(w, v, e)
	}))
	mux.HandleFunc("POST "+path+"/{id}/client", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in records.DatabaseClientWrite
		if !a.read(w, r, &in, 4<<10) {
			return
		}
		v, e := a.Store.DatabaseWrite(r.Context(), i, r.Header.Get("Idempotency-Key"), r.PathValue("id"), in)
		a.result(w, v, e)
	}))
	mux.HandleFunc("POST "+path+"/{id}/{action}", a.auth(func(w http.ResponseWriter, r *http.Request, i records.Identity) {
		var in records.DatabaseChange
		if !a.read(w, r, &in, 8<<10) {
			return
		}
		v, e := a.Store.ChangeDatabaseContract(r.Context(), i, r.Header.Get("Idempotency-Key"), r.PathValue("id"), r.PathValue("action"), in)
		a.result(w, v, e)
	}))
}
