package emojis

import (
	"regexp"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// nameChars is EmojiValidation.allowedNameCharacters.
var nameChars = regexp.MustCompile(`^[a-z0-9_]*$`)

// bindHooks binds the Emoji model's validations and hooks, so every writer
// of an emoji gets them: a valid name unique in the workspace, an image no
// other emoji uses, and the image deleted with the emoji.
func bindHooks(app core.App) {
	app.OnRecordCreate(collection).BindFunc(func(e *core.RecordEvent) error {
		if err := validateName(e.App, e.Record); err != nil {
			return err
		}
		if err := checkUniqueAttachment(e.App, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordUpdate(collection).BindFunc(func(e *core.RecordEvent) error {
		orig := e.Record.Original()

		// Sequelize validates a changed name on every save.
		if e.Record.GetString("name") != orig.GetString("name") || e.Record.GetString("teamId") != orig.GetString("teamId") {
			if err := validateName(e.App, e.Record); err != nil {
				return err
			}
		}
		if e.Record.GetString("attachmentId") != orig.GetString("attachmentId") {
			if err := checkUniqueAttachment(e.App, e.Record); err != nil {
				return err
			}
		}
		return e.Next()
	})
	app.OnRecordDelete(collection).BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}

		// The attachment is deleted as a job would, outside the emoji's
		// actor and audit options.
		return files.DeleteAttachment(e.App.WithContext(app.Context()), files.DeleteAttachmentProps{
			TeamID: e.Record.GetString("teamId"), AttachmentID: e.Record.GetString("attachmentId"),
		})
	})
}

// validateName is the name's validations and the checkUniqueName hook.
func validateName(app core.App, emoji *core.Record) error {
	name := emoji.GetString("name")
	if len([]rune(name)) > maxNameLength {
		return api.ValidationError("emoji name must be less than %d characters", maxNameLength)
	}
	if !nameChars.MatchString(name) {
		return api.ValidationError("emoji name can only contain lowercase letters, numbers, and underscores")
	}
	n, err := app.CountRecords(collection, dbx.HashExp{"name": name, "teamId": emoji.GetString("teamId")},
		dbx.Not(dbx.HashExp{"id": emoji.Id}))
	if err != nil {
		return err
	}
	if n > 0 {
		return api.ValidationError("Emoji with name %q already exists.", name)
	}
	return nil
}

// checkUniqueAttachment is the checkUniqueAttachment hook: an image is one
// emoji's only.
func checkUniqueAttachment(app core.App, emoji *core.Record) error {
	n, err := app.CountRecords(collection, dbx.HashExp{"attachmentId": emoji.GetString("attachmentId")},
		dbx.Not(dbx.HashExp{"id": emoji.Id}))
	if err != nil {
		return err
	}
	if n > 0 {
		return api.ValidationError("Attachment is already used by another emoji")
	}
	return nil
}
