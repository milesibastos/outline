// Package suggestions ports Outline's suggestions.mention endpoint
// (server/routes/api/suggestions): the documents, users, groups and
// collections the actor may mention, each section searched at once and left
// out when it takes longer than a second.
package suggestions

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"golang.org/x/sync/errgroup"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// sectionTimeLimit is the time each section of the suggestions may take
// before it is left out.
const sectionTimeLimit = time.Second

// Register binds suggestions.mention. deps must already have its defaults
// applied.
func Register(app core.App, deps service.Deps) {
	register(app, deps, &handlers{deps: deps, titles: documents.SearchTitles, limit: sectionTimeLimit})
}

func register(app core.App, deps service.Deps, h *handlers) {
	routes := []service.Route{{Name: "suggestions.mention", Fn: h.mention}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps

	// titles searches the titles of documents (documents.SearchTitles).
	titles func(r *service.Request, text string, offset, limit int) ([]*policy.Document, error)

	// limit is the time limit of each section.
	limit time.Duration
}

func (h *handlers) mention(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	text, err := b.String("query")
	if err != nil {
		return err
	}
	s := search{r: r, text: text, page: page}

	data := map[string]any{
		"documents": []map[string]any{}, "users": []map[string]any{},
		"groups": []any{}, "collections": []map[string]any{},
		"familiarity": map[string]float64{},
	}
	var mu sync.Mutex
	var timedOut []string
	g, ctx := errgroup.WithContext(r.Ctx)
	section := func(name string, run func(context.Context) (map[string]any, error)) {
		g.Go(func() error {
			out, err := within(ctx, h.limit, run)
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, errTimedOut) {
				timedOut = append(timedOut, name)
				return nil
			}
			for k, v := range out {
				data[k] = v
			}
			return err
		})
	}
	section("documents", func(ctx context.Context) (map[string]any, error) {
		docs, err := h.titles(r, text, page.Offset, page.Limit)
		if err != nil {
			return nil, err
		}
		out, err := r.Present.Documents(ctx, docs, present.DocumentOptions{})
		return map[string]any{"documents": out}, err
	})
	section("users", func(context.Context) (map[string]any, error) { return s.users(h.defaultLanguage()) })
	section("groups", func(context.Context) (map[string]any, error) { return s.groups() })
	section("collections", s.collections)
	if err := g.Wait(); err != nil {
		return err
	}
	if len(timedOut) > 0 {
		r.E.App.Logger().Warn("suggestions.mention left out slow sections", "sections", timedOut)
	}
	return api.OK(r.E, map[string]any{"pagination": page.Info(), "data": data})
}

// defaultLanguage is DEFAULT_LANGUAGE, for the users the actor may read the
// details of.
func (h *handlers) defaultLanguage() string {
	if l := h.deps.Auth.DefaultLanguage; l != "" {
		return l
	}
	return "en_US"
}

// errTimedOut is a section that took longer than its time limit.
var errTimedOut = errors.New("suggestions: section timed out")

// within is withinTimeLimit: run's result, or errTimedOut when it takes
// longer than limit. run gets a context that is canceled then, but is not
// waited for, as Node does not wait for the slow promise.
func within[T any](ctx context.Context, limit time.Duration, run func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := run(ctx)
		done <- result{v, err}
	}()
	select {
	case res := <-done:
		if res.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.err = errTimedOut
		}
		return res.v, res.err
	case <-ctx.Done():
		var zero T
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return zero, errTimedOut
		}
		return zero, ctx.Err()
	}
}

// search is one suggestions.mention request: the query text and page.
type search struct {
	r    *service.Request
	text string
	page api.Pagination
}

// contains is unaccent(LOWER(column)) like '%text%'. SQLite has no
// unaccent, and its lower() folds ASCII only.
func contains(column, text string) dbx.Expression {
	return dbx.NewExp("instr(lower("+column+"), lower({:suggest})) > 0", dbx.Params{"suggest": text})
}

// actorGroups selects the groups the actor is a member of (User.groupIds),
// with the actor's id bound as {:familiar}.
const actorGroups = `SELECT gu.groupId FROM group_users gu
	JOIN groups g ON g.id = gu.groupId AND g.deletedAt = ''
	WHERE gu.userId = {:familiar}`

// users are the team's active users matching the text by name, or by email
// when the actor may read the team's emails, those who share the most
// groups with the actor first (FamiliarityHelper.userOrder), with their
// familiarity scores.
func (s search) users(defaultLanguage string) (map[string]any, error) {
	actor, app := s.r.Actor, s.r.E.App
	if !policy.CanListUsers(actor) {
		return nil, nil
	}
	q := app.RecordQuery("users").AndWhere(dbx.HashExp{
		"users.teamId": actor.TeamID(), "users.suspendedAt": "", "users.deletedAt": "",
	})
	if s.text != "" {
		match := contains("[[users.name]]", s.text)
		if policy.CanReadTeamEmails(actor) {
			match = dbx.Or(match, contains("[[users.email]]", s.text))
		}
		q.AndWhere(match)
	}
	var users []*core.Record
	err := q.OrderBy(
		"(SELECT COUNT(*) FROM group_users f WHERE f.userId = [[users.id]] AND f.groupId IN ("+actorGroups+")) DESC",
		"[[users.name]] COLLATE NOCASE ASC",
	).AndBind(dbx.Params{"familiar": actor.ID()}).
		Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).All(&users)
	if err != nil {
		return nil, err
	}
	familiarity, err := familiarity(app, actor.ID(), users)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(users))
	for i, u := range users {
		out[i] = present.UserWith(u, present.UserOptions{
			IncludeEmail:    policy.CanUser(actor, "readEmail", u),
			IncludeDetails:  policy.CanUser(actor, "readDetails", u),
			DefaultLanguage: defaultLanguage,
		})
	}
	return map[string]any{"users": out, "familiarity": familiarity}, nil
}

// The familiarity scores of FamiliarityHelper: a user starts at 1 and gains
// half a point for each group shared with the actor, up to 3.
const (
	defaultScore      = 1
	sharedGroupWeight = 0.5
	maxScore          = 3
)

// familiarity is FamiliarityHelper.forUsers: the scores of the users who
// share a group with the actor, by user id.
func familiarity(app core.App, actorID string, users []*core.Record) (map[string]float64, error) {
	scores := map[string]float64{}
	if len(users) == 0 {
		return scores, nil
	}
	ids := make([]any, len(users))
	for i, u := range users {
		ids[i] = u.Id
	}
	var rows []struct {
		UserID string `db:"userId"`
		Shared int    `db:"shared"`
	}
	err := app.DB().Select("userId", "count(*) AS shared").From("group_users").
		Where(dbx.In("userId", ids...)).
		AndWhere(dbx.NewExp("groupId IN ("+actorGroups+")", dbx.Params{"familiar": actorID})).
		GroupBy("userId").All(&rows)
	for _, row := range rows {
		scores[row.UserID] = math.Min(defaultScore+sharedGroupWeight*float64(row.Shared), maxScore)
	}
	return scores, err
}

// groups are the team's groups that can be mentioned whose name matches
// the text, by name.
func (s search) groups() (map[string]any, error) {
	actor, app := s.r.Actor, s.r.E.App
	if !policy.CanListGroups(actor) {
		return nil, nil
	}
	q := app.RecordQuery("groups").AndWhere(dbx.HashExp{
		"groups.teamId": actor.TeamID(), "groups.disableMentions": false, "groups.deletedAt": "",
	})
	if s.text != "" {
		q.AndWhere(contains("[[groups.name]]", s.text))
	}
	var groups []*core.Record
	err := q.OrderBy("[[groups.name]] COLLATE NOCASE ASC").
		Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).All(&groups)
	if err != nil {
		return nil, err
	}
	out, err := present.Groups(app, groups)
	return map[string]any{"groups": out}, err
}

// collections is searchCollectionsForUser: the collections the actor can
// read whose name matches the text, by name, presented without their data.
func (s search) collections(ctx context.Context) (map[string]any, error) {
	q := s.r.E.App.RecordQuery("collections").AndWhere(policy.AccessibleCollections(s.r.Actor, false))
	if s.text != "" {
		q.AndWhere(contains("[[collections.name]]", s.text))
	}
	var collections []*core.Record
	err := q.OrderBy("[[collections.name]] COLLATE NOCASE ASC").
		Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).All(&collections)
	if err != nil {
		return nil, err
	}
	out, err := s.r.Present.Collections(ctx, collections, present.CollectionOptions{OmitData: true})
	return map[string]any{"collections": out}, err
}
