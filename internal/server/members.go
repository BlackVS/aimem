package server

// The routes of the member records (docs/DESIGN-simple-team.md, section 4;
// internal/msgstore/members.go), on the local socket only. Reading them and
// a check that writes nothing are open to any caller; what writes a record,
// turns waking on and gives a session a lead is the operator's.

import (
	"encoding/json"
	"net/http"
	"os"

	"aimem/internal/msgstore"
)

func (s *Server) memberRoutes() []Route {
	return []Route{
		{"GET", "/v1/members", s.listMembers, false},
		{"POST", "/v1/members/check", s.checkMembers, false},
		{"PUT", "/v1/members/{name}", s.putMember, false},
	}
}

// memberOperator is the guard of rule W4 for `aimem wire --member`.
func (s *Server) memberOperator(w http.ResponseWriter, r *http.Request) bool {
	return s.operatorOnly(w, r, "setting up a project's members", "they run `aimem wire --member` in their own terminal")
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	members, err := db.Members()
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"members": members})
}

// checkMembers answers what each request would do. With write the caller
// means to carry them out next, so an agent's session is refused here,
// before its command has written anything.
func (s *Server) checkMembers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Members []msgstore.MemberRequest `json:"members"`
		Write   bool                     `json:"write"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "the request body is not valid: " + err.Error()})
		return
	}
	if req.Write && !s.memberOperator(w, r) {
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	host, _ := os.Hostname()
	results, err := db.CheckMembers(req.Members, localOwner(), host)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"members": results})
}

func (s *Server) putMember(w http.ResponseWriter, r *http.Request) {
	if !s.memberOperator(w, r) {
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req msgstore.MemberRequest
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	if req.Name != r.PathValue("name") {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "the body names another member than the path"})
		return
	}
	host, _ := os.Hostname()
	res, err := db.PutMember(req, localOwner(), host)
	if err != nil {
		s.nameError(w, err)
		return
	}
	if res.Registered || res.Recorded || res.Moved || res.FormerLead != "" {
		s.log.Info("member recorded", "name", req.Name, "project", req.Project, "role", req.Role, "registered", res.Registered, "waking_set", res.WakeSet)
		s.waits.signal()
	}
	s.ok(w, res)
}
