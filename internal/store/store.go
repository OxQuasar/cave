// Package store persists Cave state in PostgreSQL. Raw reads of pages,
// revisions, messages, and other private data require caller-side access checks.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrForbidden       = errors.New("forbidden")
	ErrConflict        = errors.New("conflict")
	ErrProposalChanged = errors.New("proposal revision changed")
)

type User struct {
	ID, Email, Alias, AboutMe string
	Approved, RootAdmin       bool
	ShareEmail                bool
}

type Profile struct{ ID, Alias, AboutMe string }

func (u User) DisplayAlias() string { return (Profile{ID: u.ID, Alias: u.Alias}).DisplayAlias() }

func (p Profile) DisplayAlias() string {
	if p.Alias != "" {
		return p.Alias
	}
	return "member-" + p.ID[:min(len(p.ID), 12)]
}

type Page struct {
	ID, Slug, Title, Kind, OwnerID, LiveID, About, CreatorID, PublishedID string
	// Only subpages have a parent and a separate community root.
	ParentID, CommunityID, CommunitySlug string
	// Slug remains the stable preview key; these optional overrides name app URLs.
	PublicSlug, CommunityPublicSlug string
	// The creation preference is not a reserved route. Only PublicSlug affects routing.
	RequestedURLSlug   string `json:"-"`
	UnpublishedOwnerID string
	OpenJoin           bool
}

func (p Page) IsCommunity() bool   { return p.Kind == "shared" }
func (p Page) IsSubpage() bool     { return p.CommunityID != "" }
func (p Page) IsUnpublished() bool { return p.UnpublishedOwnerID != "" }

// MayEdit checks page ownership, not the member's account or session.
func (p Page) MayEdit(userID string) bool {
	return userID != "" && (p.IsCommunity() && (!p.IsUnpublished() || p.UnpublishedOwnerID == userID) ||
		p.Kind == "personal" && p.OwnerID == userID)
}

func (p Page) RootID() string {
	if p.IsSubpage() {
		return p.CommunityID
	}
	return p.ID
}

func (p Page) RootSlug() string {
	if p.IsSubpage() {
		return p.CommunitySlug
	}
	return p.Slug
}

// URLSlug names the canonical app route, not a preview route.
func (p Page) URLSlug() string {
	if p.PublicSlug != "" {
		return p.PublicSlug
	}
	return p.Slug
}

func (p Page) RootURLSlug() string {
	if !p.IsSubpage() {
		return p.URLSlug()
	}
	if p.CommunityPublicSlug != "" {
		return p.CommunityPublicSlug
	}
	return p.CommunitySlug
}

// PublicRevisionID never exposes a private personal save or the seed of an unpublished subpage.
func (p Page) PublicRevisionID() string {
	if p.IsUnpublished() {
		return ""
	}
	switch p.Kind {
	case "shared":
		return p.LiveID
	case "personal":
		return p.PublishedID
	default:
		return ""
	}
}

type Draft struct {
	PageID, UserID, BaseID, HeadID string
	SavedID, savedBaseID           string // Explicit private checkpoint for a shared page.
	CanUndoAI                      bool
	undoEpoch                      int64
}
type Revision struct {
	ID, PageID string
	Files      map[string]string
}
type Proposal struct {
	ID, PageID, AuthorID, BaseID, CandidateID, Status string
	Author                                            Profile   // Set by public reads.
	CreatedAt, UpdatedAt                              time.Time // Set by public reads; UpdatedAt is zero before any resubmission.
	Likes                                             int64     // Advisory votes, not approvals.
}
type Thread struct {
	ID, UserID, PageID string
	CreatedAt          time.Time
}
type Message struct {
	ID            int64
	Role, Content string
}

type Store struct {
	db          *sql.DB
	threadHolds atomic.Int64
}

func New(db *sql.DB) *Store { return &Store{db: db} }

type scanner interface{ Scan(...any) error }
type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func transact[T any](ctx context.Context, db *sql.DB, run func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	// Row-lock waiters must see fresh state in their next statement even if the
	// connection or database is configured with a different default isolation.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	result, err := run(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}

func (s *Store) write(ctx context.Context, run func(*sql.Tx) error) error {
	_, err := transact(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, run(tx)
	})
	return err
}

func hasSQLState(err error, code string) bool {
	var state interface{ SQLState() string }
	return errors.As(err, &state) && state.SQLState() == code
}

func lookupError(err error) error {
	if errors.Is(err, sql.ErrNoRows) || hasSQLState(err, "22P02") { // Invalid UUID input.
		return ErrNotFound
	}
	return err
}

func changed(result sql.Result, err error, none error) error {
	if err != nil {
		return lookupError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return none
	}
	if n != 1 {
		return fmt.Errorf("expected one affected row, got %d", n)
	}
	return nil
}

func collect[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	results := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, item)
	}
	return results, rows.Err()
}
