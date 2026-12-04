package collab

import (
	"net/http"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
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
	userIDs, err := narrow(e.App, req.UserIDs, "userId", "group_users", "groupId", req.GroupID)
	if err != nil {
		return err
	}
	documentIDs, err := narrow(e.App, req.DocumentIDs, "id", "documents", "outlineCollectionId", req.CollectionID)
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"userIds": userIDs, "documentIds": documentIDs})
}

// narrow returns the ids in column of the rows of table whose filter column
// is value, or ids unchanged when value is empty.
func narrow(app core.App, ids []string, column, table, filter, value string) ([]string, error) {
	if value == "" || len(ids) == 0 {
		return append([]string{}, ids...), nil
	}
	found := []string{}
	err := app.DB().Select(column).Distinct(true).From(table).
		Where(dbx.HashExp{filter: value}).AndWhere(dbx.In(column, list.ToInterfaceSlice(ids)...)).
		Column(&found)
	return found, err
}
