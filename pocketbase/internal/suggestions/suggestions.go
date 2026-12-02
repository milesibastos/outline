// Package suggestions ports Outline's suggestions.mention endpoint
// (server/routes/api/suggestions): the documents, users, groups and
// collections the actor may mention, each section searched at once and left
// out when it takes longer than a second.
package suggestions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strconv"
	"strings"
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

// Register binds suggestions.mention. deps must already have its defaults
// applied.
func Register(app core.App, deps service.Deps) {
	register(app, deps, &handlers{deps: deps, titles: documents.SearchTitles})
}

// sectionTimeLimit is the time each section of the suggestions may take
// before it is left out.
const sectionTimeLimit = time.Second

func register(app core.App, deps service.Deps, h *handlers) {
	routes := []service.Route{{Name: "suggestions.mention", Fn: h.mention}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// titleSearch searches the titles of documents (documents.SearchTitles).
type titleSearch func(ctx context.Context, r *service.Request, text string, offset, limit int) ([]*policy.Document, error)

type handlers struct {
	deps   service.Deps
	titles titleSearch
}

// section is one part of the suggestions: the keys it adds to the data.
type section func(ctx context.Context) (map[string]any, error)

func (h *handlers) mention(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}

	// The query is z.string().optional(): it may be left out, but not null.
	if b.IsNull("query") {
		return api.ValidationError("query: Invalid input: expected string, received null")
	}
	text, err := b.String("query")
	if err != nil {
		return err
	}
	language := h.deps.Auth.DefaultLanguage
	if language == "" {
		language = "en_US"
	}
	s := search{r: r, text: text, page: page, titles: h.titles, language: language}

	names := []string{"documents", "users", "groups", "collections"}
	sections := []section{s.documents, s.users, s.groups, s.collections}
	results := make([]map[string]any, len(sections))
	g, ctx := errgroup.WithContext(r.Ctx)
	for i, run := range sections {
		g.Go(func() error {
			out, err := within(ctx, sectionTimeLimit, run)
			if errors.Is(err, errTimedOut) {
				r.E.App.Logger().Warn("suggestions.mention left out a slow section", "section", names[i])
				return nil
			}
			results[i] = out
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	data := map[string]any{
		"documents": []any{}, "users": []any{}, "groups": []any{}, "collections": []any{},
		"familiarity": map[string]float64{},
	}
	for _, out := range results {
		for k, v := range out {
			data[k] = v
		}
	}
	return api.OK(r.E, map[string]any{"pagination": page.Info(), "data": data})
}

// errTimedOut is a section that took longer than its time limit.
var errTimedOut = errors.New("suggestions: section timed out")

// within is withinTimeLimit: run's result, or errTimedOut when it takes
// longer than limit. run's context is canceled then, but run is not waited
// for: not every query and presenter stops on it, as in Node. A panic in run
// is returned as an error, as the router's panic recovery does not reach
// run's goroutine.
func within(ctx context.Context, limit time.Duration, run section) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type result struct {
		out map[string]any
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("suggestions: section panicked: %v\n%s", p, debug.Stack())}
			}
		}()
		out, err := run(ctx)
		done <- result{out, err}
	}()
	var res result
	select {
	case res = <-done:
	case <-ctx.Done():
		res.err = ctx.Err()
	}
	if res.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errTimedOut
	}
	return res.out, res.err
}

// search is one suggestions.mention request.
type search struct {
	r        *service.Request
	text     string
	page     api.Pagination
	titles   titleSearch
	language string // DEFAULT_LANGUAGE, for users presented with details
}

// find runs a section's query for the page: rows that match the text, when
// there is one, in order.
func (s search) find(ctx context.Context, q *dbx.SelectQuery, match dbx.Expression, order ...string) ([]*core.Record, error) {
	if s.text != "" {
		q.AndWhere(match)
	}
	var recs []*core.Record
	err := q.OrderBy(order...).Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).
		WithContext(ctx).All(&recs)
	return recs, err
}

// contains is unaccent(LOWER(column)) like '%text%'. SQLite has no
// unaccent, and its lower() folds ASCII only.
func (s search) contains(column string) dbx.Expression {
	return dbx.NewExp("instr(lower("+column+"), lower({:suggest})) > 0", dbx.Params{"suggest": s.text})
}

// documents are the published titles that match (searchTitlesForUser).
func (s search) documents(ctx context.Context) (map[string]any, error) {
	docs, err := s.titles(ctx, s.r, s.text, s.page.Offset, s.page.Limit)
	if err != nil {
		return nil, err
	}
	out, err := s.r.Present.Documents(ctx, docs, present.DocumentOptions{})
	return map[string]any{"documents": out}, err
}

// users are the team's active users matching the text by name, or by email
// when the actor may read the team's emails, those who share the most
// groups with the actor first (FamiliarityHelper.userOrder), with their
// familiarity scores.
func (s search) users(ctx context.Context) (map[string]any, error) {
	actor, app := s.r.Actor, s.r.E.App
	if !policy.CanListUsers(actor) {
		return nil, nil
	}
	groupIDs, err := actorGroupIDs(ctx, app, actor)
	if err != nil {
		return nil, err
	}
	q := app.RecordQuery("users").AndWhere(dbx.HashExp{
		"users.teamId": actor.TeamID(), "users.suspendedAt": "", "users.deletedAt": "",
	})
	order := []string{"[[users.name]] COLLATE NOCASE ASC"}
	if len(groupIDs) > 0 {
		in, params := inGroups(groupIDs)
		q.LeftJoin("(SELECT userId, COUNT(*) AS shared FROM group_users WHERE "+in+" GROUP BY userId) f",
			dbx.NewExp("f.userId = [[users.id]]")).AndBind(params)
		order = append([]string{"COALESCE(f.shared, 0) DESC"}, order...)
	}
	match := s.contains("[[users.name]]")
	if policy.CanReadTeamEmails(actor) {
		match = dbx.Or(match, s.contains("[[users.email]]"))
	}
	users, err := s.find(ctx, q, match, order...)
	if err != nil {
		return nil, err
	}
	familiarity, err := familiarity(ctx, app, users, groupIDs)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(users))
	for i, u := range users {
		out[i] = present.UserWith(u, present.UserOptions{
			IncludeEmail:    policy.CanUser(actor, "readEmail", u),
			IncludeDetails:  policy.CanUser(actor, "readDetails", u),
			DefaultLanguage: s.language,
		})
	}
	return map[string]any{"users": out, "familiarity": familiarity}, nil
}

// actorGroupIDs is User.groupIds: the groups of the actor's team they are a
// member of.
func actorGroupIDs(ctx context.Context, app core.App, actor *policy.Actor) ([]string, error) {
	var ids []string
	err := app.DB().Select("gu.groupId").From("group_users gu").
		InnerJoin("groups g", dbx.NewExp("g.id = gu.groupId AND g.deletedAt = ''")).
		Where(dbx.HashExp{"gu.userId": actor.ID(), "g.teamId": actor.TeamID()}).WithContext(ctx).Column(&ids)
	return ids, err
}

// inGroups is "groupId IN (ids)" with the ids as its parameters, for a
// clause dbx does not bind itself.
func inGroups(ids []string) (string, dbx.Params) {
	params := dbx.Params{}
	names := make([]string, len(ids))
	for i, id := range ids {
		name := "familiar" + strconv.Itoa(i)
		params[name] = id
		names[i] = "{:" + name + "}"
	}
	return "groupId IN (" + strings.Join(names, ", ") + ")", params
}

// The familiarity scores of FamiliarityHelper: a user starts at 1 and gains
// half a point for each group shared with the actor, up to 3.
const (
	defaultScore      = 1
	sharedGroupWeight = 0.5
	maxScore          = 3
)

// familiarity is FamiliarityHelper.forUsers: the scores of the users who
// share one of the groups with the actor, by user id.
func familiarity(ctx context.Context, app core.App, users []*core.Record, groupIDs []string) (map[string]float64, error) {
	scores := map[string]float64{}
	if len(users) == 0 || len(groupIDs) == 0 {
		return scores, nil
	}
	ids := make([]any, len(users))
	for i, u := range users {
		ids[i] = u.Id
	}
	in, params := inGroups(groupIDs)
	var rows []struct {
		UserID string `db:"userId"`
		Shared int    `db:"shared"`
	}
	err := app.DB().Select("userId", "count(*) AS shared").From("group_users").
		Where(dbx.In("userId", ids...)).AndWhere(dbx.NewExp(in, params)).
		GroupBy("userId").WithContext(ctx).All(&rows)
	for _, row := range rows {
		scores[row.UserID] = math.Min(defaultScore+sharedGroupWeight*float64(row.Shared), maxScore)
	}
	return scores, err
}

// groups are the team's groups that can be mentioned whose name matches
// the text, by name.
func (s search) groups(ctx context.Context) (map[string]any, error) {
	actor, app := s.r.Actor, s.r.E.App
	if !policy.CanListGroups(actor) {
		return nil, nil
	}
	q := app.RecordQuery("groups").AndWhere(dbx.HashExp{
		"groups.teamId": actor.TeamID(), "groups.disableMentions": false, "groups.deletedAt": "",
	})
	groups, err := s.find(ctx, q, s.contains("[[groups.name]]"), "[[groups.name]] COLLATE NOCASE ASC")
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
	collections, err := s.find(ctx, q, s.contains("[[collections.name]]"), "[[collections.name]] COLLATE NOCASE ASC")
	if err != nil {
		return nil, err
	}
	out, err := s.r.Present.Collections(ctx, collections, present.CollectionOptions{OmitData: true})
	return map[string]any{"collections": out}, err
}
