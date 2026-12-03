package collab

import (
	"net/http"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
)

type scopeRequest struct {
	GroupID      string   `json:"groupId"`
	UserIDs      []string `json:"userIds"`
	CollectionID string   `json:"collectionId"`
	DocumentIDs  []string `json:"documentIds"`
}

// scope narrows the connections an access change closes, the database half
// of AuthenticationExtension.disconnect. The sidecar sends the users and
// documents of its open connections, and gets back those of the users who
// are members of groupId, and those of the documents in collectionId,
// deleted ones included. Without groupId or collectionId, the ids come back
// unchanged.
func (h *handlers) scope(e *core.RequestEvent) error {
	var req scopeRequest
	if err := e.BindBody(&req); err != nil {
		return fail(e, http.StatusBadRequest, "validation_error", "The body must be a scope")
	}
	userIDs, err := narrow(e.App, req.UserIDs, "userId", "group_users", dbx.HashExp{"groupId": req.GroupID}, req.GroupID != "")
	if err != nil {
		return err
	}
	documentIDs, err := narrow(e.App, req.DocumentIDs, "id", "documents", dbx.HashExp{"outlineCollectionId": req.CollectionID}, req.CollectionID != "")
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"userIds": userIDs, "documentIds": documentIDs})
}

// narrow returns the ids that have a row of table matching where in column,
// or ids unchanged when apply is false.
func narrow(app core.App, ids []string, column, table string, where dbx.HashExp, apply bool) ([]string, error) {
	if !apply || len(ids) == 0 {
		return append([]string{}, ids...), nil
	}
	found := []string{}
	err := app.DB().Select(column).Distinct(true).From(table).
		Where(where).AndWhere(dbx.In(column, list.ToInterfaceSlice(ids)...)).
		Column(&found)
	return found, err
}
