package org

import ntxctx "github.com/thescaffold/gox-packages/libs/core/context"

type Ctx struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
}

type TeamReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	Description string            `json:"description"`
	ParentID    string            `json:"parentId"`
}

type TeamUpdateReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Id          string            `param:"id"`
	Name        *string           `json:"name"`
	Description *string           `json:"description"`
	ParentID    *string           `json:"parentId"`
}

// KindReq changes what kind of unit a team is.
type KindReq struct {
	Ctx  ntxctx.NTXContext `context:"ntx"`
	Id   string            `param:"id"`
	Kind string            `json:"kind"`
}

// MoveReq asks what a move would change.
type MoveReq struct {
	Ctx      ntxctx.NTXContext `context:"ntx"`
	Id       string            `param:"id"`
	ParentID string            `query:"parentId"`
}

type IDReq struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
	Id  string            `param:"id"`
}

type MemberReq struct {
	Ctx    ntxctx.NTXContext `context:"ntx"`
	Id     string            `param:"id"`
	UserID string            `json:"userId"`
	Role   string            `json:"role"`
}

type MemberRemoveReq struct {
	Ctx    ntxctx.NTXContext `context:"ntx"`
	Id     string            `param:"id"`
	UserID string            `param:"userId"`
}

type RoleReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Permissions []string          `json:"permissions"`
}

type RoleUpdateReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Id          string            `param:"id"`
	Name        *string           `json:"name"`
	Description *string           `json:"description"`
	Permissions *[]string         `json:"permissions"`
}

type AssignReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Id          string            `param:"id"`
	SubjectType string            `json:"subjectType"`
	SubjectID   string            `json:"subjectId"`
	// UnitID limits the role to a unit and everything beneath it; empty is the whole workspace.
	UnitID string `json:"unitId"`
}

type UnassignReq struct {
	Ctx         ntxctx.NTXContext `context:"ntx"`
	Id          string            `param:"id"`
	SubjectType string            `param:"subjectType"`
	SubjectID   string            `param:"subjectId"`
	UnitID      string            `query:"unitId"`
}

// SeatReq changes a person's seat (owner, admin, member, guest… see org.SeatRoles).
type SeatReq struct {
	UserID string            `param:"userId"`
	Role   string            `json:"role"`
	Ctx    ntxctx.NTXContext `context:"ntx"`
}

// SeatRemoveReq takes a person out of the workspace.
type SeatRemoveReq struct {
	UserID string            `param:"userId"`
	Ctx    ntxctx.NTXContext `context:"ntx"`
}
