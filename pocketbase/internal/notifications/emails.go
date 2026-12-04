package notifications

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// emailsProcessor is EmailsProcessor's name.
const emailsProcessor = "EmailsProcessor"

// emailDelay is how long most notification emails wait, so a notification
// seen in the app meanwhile is not emailed. Document updates and mentions
// are not delayed: their notifications are already.
const emailDelay = time.Minute

// emails is EmailsProcessor: it schedules the email of each new
// notification, unless its user is suspended.
func (t *tasks) emails(_ context.Context, app core.App, ev events.Event) error {
	n, err := app.FindRecordById(notificationsName, ev.ModelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	// The notification's user, actor and team must all exist, as Node
	// loads them with required includes.
	user, err := findUser(app, n.GetString("userId"))
	if err != nil || user == nil {
		return err
	}
	actor, err := findUser(app, n.GetString("actorId"))
	if err != nil || actor == nil {
		return err
	}
	team, err := findLive(app, "teams", n.GetString("teamId"))
	if err != nil || team == nil {
		return err
	}
	if suspended, err := isSuspended(app, user); err != nil || suspended {
		return err
	}

	to := mail.Recipient{To: user.GetString("email"), Language: user.GetString("language")}
	userID, documentID, actorName := user.Id, n.GetString("documentId"), actor.GetString("name")
	teamURL := auth.TeamURL(t.auth, team)
	comment := mail.CommentEmail{
		Recipient: to, UserID: userID, DocumentID: documentID, ActorName: actorName,
		CommentID: n.GetString("commentId"), TeamURL: teamURL,
	}
	mention := mail.DocumentMention{
		Recipient: to, DocumentID: documentID, RevisionID: n.GetString("revisionId"),
		UserID: userID, ActorName: actorName, TeamURL: teamURL,
	}
	collection := mail.CollectionAdded{
		Recipient: to, UserID: userID, CollectionID: n.GetString("outlineCollectionId"), ActorName: actorName, TeamURL: teamURL,
	}
	document := mail.DocumentAdded{Recipient: to, UserID: userID, DocumentID: documentID, ActorName: actorName, TeamURL: teamURL}

	var email mail.Template
	delay := emailDelay
	switch event := n.GetString("event"); event {
	case mail.EventUpdateDocument, mail.EventPublishDocument:
		email, delay = &mail.DocumentPublishedOrUpdatedEmail{
			Recipient: to, UserID: userID, EventType: event, RevisionID: n.GetString("revisionId"),
			DocumentID: documentID, TeamURL: teamURL, ActorID: actor.Id, ActorName: actorName,
		}, 0
	case mail.EventAddUserToDocument:
		email = &mail.DocumentSharedEmail{DocumentAdded: document, MembershipID: n.GetString("membershipId")}
	case mail.EventAddOwnerToDocument:
		email = &mail.DocumentOwnerAddedEmail{DocumentAdded: document}
	case mail.EventAddOwnerToCollection:
		email = &mail.CollectionOwnerAddedEmail{CollectionAdded: collection}
	case mail.EventAddUserToCollection:
		email = &mail.CollectionSharedEmail{CollectionAdded: collection}
	case mail.EventGroupMentionedInDocument:
		email, delay = &mail.GroupDocumentMentionedEmail{DocumentMention: mention, GroupID: n.GetString("groupId")}, 0
	case mail.EventMentionedInDocument:
		email, delay = &mail.DocumentMentionedEmail{DocumentMention: mention}, 0
	case mail.EventGroupMentionedInComment:
		email = &mail.GroupCommentMentionedEmail{CommentEmail: comment, GroupID: n.GetString("groupId")}
	case mail.EventMentionedInComment:
		email = &mail.CommentMentionedEmail{CommentEmail: comment}
	case mail.EventCreateCollection:
		email = &mail.CollectionCreatedEmail{Recipient: to, UserID: userID, CollectionID: n.GetString("outlineCollectionId"), TeamURL: teamURL}
	case mail.EventCreateComment:
		email = &mail.CommentCreatedEmail{CommentEmail: comment}
	case mail.EventResolveComment:
		email = &mail.CommentResolvedEmail{CommentEmail: comment}
	case mail.EventExportCompleted:
		if email, err = exportEmail(app, n, mail.Export{Recipient: to, UserID: userID, TeamURL: teamURL, TeamID: team.Id}); err != nil || email == nil {
			return err
		}
	case mail.EventRequestDocumentAccess:
		email = &mail.DocumentAccessRequestEmail{Recipient: to, UserID: userID, DocumentID: documentID, ActorID: actor.Id, TeamURL: teamURL}
	default:
		return nil
	}
	return mail.ScheduleNotification(app, email, n.Id, delay)
}

// exportEmail is the email of a finished export: its link when it is
// complete, or the failure; nil while it is neither.
func exportEmail(app core.App, n *core.Record, export mail.Export) (mail.Template, error) {
	id := n.GetString("fileOperationId")
	if id == "" {
		return nil, nil
	}
	op, err := findLive(app, "file_operations", id)
	if err != nil || op == nil {
		return nil, err
	}
	switch op.GetString("state") {
	case "complete":
		return &mail.ExportSuccessEmail{Export: export, ID: op.Id}, nil
	case "error":
		return &mail.ExportFailureEmail{Export: export}, nil
	}
	return nil, nil
}
