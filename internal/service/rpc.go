package service

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"golang.org/x/text/encoding/unicode"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/sieve"
	"github.com/LowBloat/LowMail/internal/threads"
)

// The one API of the interface: a method and its parameters. The web server
// offers it as POST /api/rpc/<method> and the desktop app as the rpc command,
// so both run the same code. Files (uploads, downloads) are up to each.

// dispatch answers a request. A method without a result answers null.
func (c *Client) dispatch(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	area, _, _ := strings.Cut(method, ".")
	switch area {
	case "folders":
		return c.dispatchFolders(ctx, method, raw)
	case "messages":
		return c.dispatchMessages(ctx, method, raw)
	case "compose", "scheduled":
		return c.dispatchCompose(ctx, method, raw)
	case "labels":
		return c.dispatchLabels(ctx, method, raw)
	case "contacts":
		return c.dispatchContacts(ctx, method, raw)
	case "calendar":
		return c.dispatchCalendar(ctx, method, raw)
	case "dav", "agenda":
		return c.dispatchDAV(ctx, method, raw)
	case "screener":
		return c.dispatchScreener(ctx, method, raw)
	case "ai":
		return c.dispatchAI(ctx, method, raw)
	case "followups":
		return c.dispatchFollowUps(ctx, method, raw)
	case "pgp":
		return c.dispatchPGP(ctx, method, raw)
	}
	return c.dispatchAccount(ctx, method, raw)
}

type (
	pathParams struct {
		Path string `json:"path"`
	}
	idParams struct {
		ID string `json:"id"`
	}
	messageParams struct {
		Folder string `json:"folder"`
		UID    uint32 `json:"uid"`
	}
	messagesParams struct {
		Folder string   `json:"folder"`
		UIDs   []uint32 `json:"uids"`
	}
	pathResult struct {
		Path string `json:"path"`
	}
)

// dispatchAccount answers what is about the account as a whole.
func (c *Client) dispatchAccount(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "account.info":
		return c.Info(), nil
	case "quota.get":
		return result(c.quota(ctx))

	case "settings.get":
		settings, ok, err := c.store.Value[jsontext.Value](c.owner, "settings")
		if !ok {
			settings = jsontext.Value("{}")
		}
		return result(settings, err)
	case "settings.set":
		return perform(raw, func(p struct {
			Settings jsontext.Value `json:"settings"`
		}) error {
			return c.store.SetValue(c.owner, "settings", p.Settings)
		})

	case "cache.status":
		return c.cacheStatus(), nil
	case "cache.configure":
		return answer(raw, func(p struct {
			Enabled *bool   `json:"enabled"`
			MaxMB   *uint32 `json:"maxMb"`
		}) (cache.Status, error) {
			return c.configureCache(p.Enabled, p.MaxMB)
		})
	case "cache.clear":
		return result(c.clearCache())

	case "searches.list":
		return result(c.store.SavedSearches(c.owner))
	case "searches.save":
		return answer(raw, func(p struct {
			Search model.SavedSearch `json:"search"`
		}) (model.SavedSearch, error) {
			return c.store.SaveSearch(c.owner, p.Search)
		})
	case "searches.delete":
		return perform(raw, func(p idParams) error { return c.store.DeleteSearch(c.owner, p.ID) })

	case "identities.list":
		return result(c.identities())
	case "identities.save":
		return answer(raw, func(p struct {
			Identity model.Identity `json:"identity"`
		}) (model.Identity, error) {
			return c.store.SaveIdentity(c.owner, p.Identity)
		})
	case "identities.delete":
		return perform(raw, func(p idParams) error { return c.store.DeleteIdentity(c.owner, p.ID) })

	case "uploads.delete":
		return perform(raw, func(p idParams) error {
			c.uploads.remove(p.ID)
			return nil
		})

	case "filters.get":
		return result(c.filters(ctx))
	case "filters.save":
		return perform(raw, func(p struct {
			Filters sieve.Filters `json:"filters"`
		}) error {
			return c.saveFilters(ctx, &p.Filters)
		})
	}
	return nil, unknownMethod(method)
}

func (c *Client) dispatchFolders(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "folders.list":
		return answer(raw, func(p struct {
			Counts bool `json:"counts" default:"true"`
		}) ([]model.Folder, error) {
			return c.listFolders(ctx, p.Counts)
		})
	case "folders.counts":
		return answer(raw, func(p struct {
			Paths []string `json:"paths"`
		}) ([]model.FolderCount, error) {
			return c.folderCounts(ctx, p.Paths)
		})
	case "folders.create":
		return answer(raw, func(p struct {
			Parent *string `json:"parent"`
			Name   string  `json:"name"`
		}) (pathResult, error) {
			path, err := c.createFolder(ctx, p.Parent, p.Name)
			return pathResult{path}, err
		})
	case "folders.rename":
		return answer(raw, func(p struct {
			Path string `json:"path"`
			Name string `json:"name"`
			// Parent is there to move the folder; null: to the top.
			Parent jsontext.Value `json:"parent" default:""`
		}) (pathResult, error) {
			var parent *string
			if p.Parent != nil {
				parent = new(string)
				if err := json.Unmarshal(p.Parent, parent); err != nil {
					return pathResult{}, badParams(err)
				}
			}
			path, err := c.renameFolder(ctx, p.Path, p.Name, parent)
			return pathResult{path}, err
		})
	case "folders.delete":
		return perform(raw, func(p pathParams) error { return c.deleteFolder(ctx, p.Path) })
	case "folders.subscribe":
		return perform(raw, func(p struct {
			pathParams
			Subscribed bool `json:"subscribed"`
		}) error {
			return c.subscribeFolder(ctx, p.Path, p.Subscribed)
		})
	case "folders.empty":
		return perform(raw, func(p pathParams) error { return c.emptyFolder(ctx, p.Path) })
	case "folders.markRead":
		return perform(raw, func(p pathParams) error { return c.markFolderRead(ctx, p.Path) })
	}
	return nil, unknownMethod(method)
}

func (c *Client) dispatchMessages(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "messages.list":
		return answer(raw, func(p struct {
			Folder string       `json:"folder"`
			Offset uint32       `json:"offset" default:"0"`
			Limit  uint32       `json:"limit" default:"100"`
			Sort   model.Sort   `json:"sort" default:"{}"`
			Filter model.Filter `json:"filter" default:"{}"`
			// Group by conversation (the page has Threads).
			Group bool `json:"group" default:"false"`
			// Cached: from the local copy alone, at once; null when it does
			// not have the folder.
			Cached bool `json:"cached" default:"false"`
		}) (*model.MessagePage, error) {
			q := listQuery{p.Folder, p.Offset, p.Limit, p.Sort, &p.Filter}
			switch {
			case p.Cached:
				return c.listCached(q, p.Group), nil
			case p.Group:
				return c.listConversations(ctx, q)
			}
			return c.list(ctx, q)
		})
	case "messages.summaries":
		return answer(raw, func(p messagesParams) ([]model.MessageSummary, error) {
			return c.summaries(ctx, p.Folder, p.UIDs)
		})
	case "messages.searchAll":
		return answer(raw, func(p struct {
			Filter model.Filter `json:"filter"`
			// Group by conversation: {items, threads} instead of the list.
			Group bool `json:"group" default:"false"`
			// Cached: from the local copy alone, at once; null without one.
			Cached bool `json:"cached" default:"false"`
		}) (any, error) {
			return c.searchFor(ctx, &p.Filter, p.Group, p.Cached)
		})
	case "messages.get":
		return answer(raw, func(p struct {
			messageParams
			AllowRemote bool `json:"allowRemote" default:"false"`
			MarkSeen    bool `json:"markSeen" default:"false"`
		}) (*model.Message, error) {
			return c.message(ctx, p.Folder, p.UID, reading{allowRemote: p.AllowRemote, markSeen: p.MarkSeen, decrypt: true})
		})
	case "messages.thread":
		return answer(raw, func(p messageParams) ([]model.MessageSummary, error) {
			return c.conversation(ctx, p.Folder, p.UID)
		})
	case "messages.attachmentData":
		type data struct {
			URL string `json:"url"`
		}
		return answer(raw, func(p struct {
			messageParams
			Part string `json:"part"`
		}) (data, error) {
			url, err := c.attachmentData(ctx, p.Folder, p.UID, p.Part)
			return data{url}, err
		})
	case "messages.source":
		type source struct {
			Source string `json:"source"`
		}
		return answer(raw, func(p messageParams) (source, error) {
			raw, err := c.raw(ctx, p.Folder, p.UID)
			if err != nil {
				return source{}, err
			}
			// U+FFFD in the place of what is not UTF-8.
			text, err := unicode.UTF8.NewDecoder().Bytes(raw)
			return source{string(text)}, err
		})
	case "messages.flags":
		return perform(raw, func(p struct {
			messagesParams
			Change flagChange `json:"change"`
		}) error {
			return c.setFlags(ctx, p.Folder, p.UIDs, p.Change)
		})
	case "messages.move", "messages.copy":
		return answer(raw, func(p struct {
			messagesParams
			Dest string `json:"dest"`
		}) (moved, error) {
			if method == "messages.copy" {
				return c.copyMessages(ctx, p.Folder, p.UIDs, p.Dest)
			}
			return c.moveMessages(ctx, p.Folder, p.UIDs, p.Dest)
		})
	case "messages.delete":
		return answer(raw, func(p struct {
			messagesParams
			Permanent bool `json:"permanent" default:"false"`
		}) (*moved, error) {
			return c.deleteMessages(ctx, p.Folder, p.UIDs, p.Permanent)
		})
	case "messages.archive":
		return answer(raw, func(p messagesParams) (moved, error) { return c.archive(ctx, p.Folder, p.UIDs) })
	case "messages.junk":
		return answer(raw, func(p struct {
			messagesParams
			Junk bool `json:"junk"`
		}) (moved, error) {
			return c.junk(ctx, p.Folder, p.UIDs, p.Junk)
		})
	case "messages.labels":
		return perform(raw, func(p struct {
			messagesParams
			Add    []string `json:"add" default:""`
			Remove []string `json:"remove" default:""`
		}) error {
			return c.setLabels(ctx, p.Folder, p.UIDs, p.Add, p.Remove)
		})
	case "messages.snooze":
		return answer(raw, func(p struct {
			messagesParams
			Until int64 `json:"until"`
		}) (moved, error) {
			return c.snooze(ctx, p.Folder, p.UIDs, p.Until)
		})
	case "messages.unsnooze":
		return perform(raw, func(p messagesParams) error { return c.unsnooze(ctx, p.Folder, p.UIDs) })
	case "messages.sendReceipt":
		return perform(raw, func(p messageParams) error { return c.sendReceipt(ctx, p.Folder, p.UID) })
	case "messages.unsubscribe":
		return answer(raw, func(p struct {
			messageParams
			// Method: another way the message offers, after the first failed.
			Method   *model.UnsubscribeMethod `json:"method"`
			SaveCopy bool                     `json:"saveCopy" default:"true"`
		}) (model.UnsubscribeResult, error) {
			return c.unsubscribe(ctx, p.Folder, p.UID, p.Method, p.SaveCopy)
		})

	// The outbox ("undo send").
	case "messages.sendLater":
		return answer(raw, func(p struct {
			Draft *model.Draft `json:"draft"`
			// Message is another name for Draft.
			Message  *model.Draft `json:"message"`
			SaveCopy bool         `json:"saveCopy" default:"true"`
			// DelaySeconds from now, by the engine's clock.
			DelaySeconds *uint32 `json:"delaySeconds"`
			SendAt       *int64  `json:"sendAt"`
		}) (model.OutboxItem, error) {
			draft := p.Draft
			if draft == nil {
				draft = p.Message
			}
			switch {
			case draft == nil:
				return model.OutboxItem{}, badParams(missingField("draft"))
			case p.SendAt != nil:
				return c.sendLater(*draft, p.SaveCopy, *p.SendAt)
			case p.DelaySeconds != nil:
				return c.sendLater(*draft, p.SaveCopy, time.Now().Add(time.Duration(*p.DelaySeconds)*time.Second).UnixMilli())
			}
			return model.OutboxItem{}, apperr.NewInvalid("Say when to send the message.")
		})
	case "messages.cancelSend":
		return answer(raw, func(p idParams) (model.Draft, error) { return c.outbox.Cancel(p.ID) })
	case "messages.outboxDismiss":
		return perform(raw, func(p idParams) error { return c.outbox.Dismiss(p.ID) })
	case "messages.outbox":
		return c.outbox.List(), nil
	}
	return nil, unknownMethod(method)
}

// searchFor searches every folder: on the server, or in the local copy.
func (c *Client) searchFor(ctx context.Context, filter *model.Filter, group, cached bool) (any, error) {
	var items []model.MessageSummary
	if cached {
		if filter.Query != nil {
			if err := imap.ValidateQuery(filter.Query); err != nil {
				return nil, err
			}
		}
		var ok bool
		if items, ok = c.searchCopy(filter, maxFound); !ok {
			return nil, nil
		}
	} else {
		var err error
		if items, err = c.searchAll(ctx, filter); err != nil {
			return nil, err
		}
	}
	if group {
		return model.GroupedResults{Items: items, Threads: threads.GroupSummaries(items)}, nil
	}
	return items, nil
}

func (c *Client) dispatchCompose(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "compose.prepare":
		return answer(raw, func(p struct {
			Mode   model.ComposeMode  `json:"mode" default:""`
			Source *model.MessageRef  `json:"source"`
			HTML   bool               `json:"html" default:"true"`
			Style  compose.QuoteStyle `json:"style" default:"{}"`
		}) (model.Draft, error) {
			return c.prepare(ctx, p.Mode, p.Source, p.HTML, p.Style)
		})
	case "compose.saveDraft":
		return answer(raw, func(p struct {
			Draft model.Draft `json:"draft"`
		}) (model.Draft, error) {
			return c.saveDraft(ctx, p.Draft)
		})
	case "compose.discardDraft":
		return perform(raw, func(p messageParams) error { return c.discardDraft(ctx, model.MessageRef(p)) })
	case "compose.send":
		return answer(raw, func(p struct {
			Draft    model.Draft `json:"draft"`
			SaveCopy bool        `json:"saveCopy" default:"true"`
		}) (model.SendResult, error) {
			return c.send(ctx, p.Draft, p.SaveCopy)
		})
	case "compose.suggest":
		return answer(raw, func(p struct {
			Query string `json:"query"`
		}) ([]model.Address, error) {
			return c.suggest(p.Query)
		})

	case "scheduled.create":
		return answer(raw, func(p struct {
			Draft    model.Draft `json:"draft"`
			SaveCopy bool        `json:"saveCopy" default:"true"`
			SendAt   int64       `json:"sendAt"`
		}) (model.ScheduledItem, error) {
			return c.scheduleSend(ctx, p.Draft, p.SaveCopy, p.SendAt)
		})
	case "scheduled.list":
		return result(c.scheduled.List())
	case "scheduled.cancel":
		return answer(raw, func(p idParams) (model.Draft, error) { return c.cancelScheduled(p.ID) })
	case "scheduled.reschedule":
		return answer(raw, func(p struct {
			idParams
			SendAt int64 `json:"sendAt"`
		}) (model.ScheduledItem, error) {
			return c.scheduled.Reschedule(p.ID, p.SendAt, nowMS())
		})
	}
	return nil, unknownMethod(method)
}

func (c *Client) dispatchLabels(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "labels.list":
		return result(c.labels(ctx))
	case "labels.save":
		return answer(raw, func(p struct {
			Label model.Label `json:"label"`
		}) (model.Label, error) {
			return c.saveLabel(ctx, p.Label)
		})
	case "labels.delete":
		return perform(raw, func(p idParams) error { return c.deleteLabel(ctx, p.ID) })
	}
	return nil, unknownMethod(method)
}

// dispatchCalendar is about the invitations in messages; the calendars
// themselves are agenda.* and dav.*.
func (c *Client) dispatchCalendar(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "calendar.respond":
		return answer(raw, func(p inviteAnswer) (inviteAnswered, error) { return c.respondInvite(ctx, p) })
	case "calendar.addEvent":
		return answer(raw, func(p struct {
			inviteRef
			Calendar *string `json:"calendar"`
		}) (dav.CalendarOutcome, error) {
			return c.addToCalendar(ctx, p.inviteRef, p.Calendar)
		})
	case "calendar.removeEvent":
		return answer(raw, func(p inviteRef) (dav.CalendarOutcome, error) { return c.removeFromCalendar(ctx, p) })
	}
	return nil, unknownMethod(method)
}

func unknownMethod(method string) error {
	return apperr.NewNotFound("Unknown method: " + method)
}

// answer calls run with the parameters of a request.
func answer[P, R any](raw jsontext.Value, run func(p P) (R, error)) (any, error) {
	p, err := params[P](raw)
	if err != nil {
		return nil, err
	}
	return result(run(p))
}

// perform is answer for a method without a result.
func perform[P any](raw jsontext.Value, run func(p P) error) (any, error) {
	p, err := params[P](raw)
	if err != nil {
		return nil, err
	}
	return nil, run(p)
}

// result is what a function returned, as Dispatch returns it: nothing but the
// error when there is one.
func result[R any](v R, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return v, nil
}

// params reads the parameters of a request as the struct T; null and nothing
// at all count as {}. The fields of T say what a request must have:
//
//   - a pointer may be missing or null, and is nil then;
//   - a field with a default tag may be missing. The tag is the JSON it gets
//     then; an empty one leaves the zero value;
//   - any other must be there.
//
// Only pointers and jsontext.Value take null. Names the struct does not have
// are ignored, in case the page is newer than the engine or the other way
// round.
func params[T any](raw jsontext.Value) (T, error) {
	var p T
	if err := readParams(raw, &p); err != nil {
		return *new(T), badParams(err)
	}
	return p, nil
}

func readParams(raw jsontext.Value, into any) error {
	if len(raw) == 0 || raw.Kind() == 'n' {
		raw = jsontext.Value("{}")
	}
	var given map[string]jsontext.Value
	if err := json.Unmarshal(raw, &given); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return err
	}
	v := reflect.ValueOf(into).Elem()
	for _, field := range reflect.VisibleFields(v.Type()) {
		if field.Anonymous {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		value, there := given[name]
		if there {
			if value.Kind() == 'n' && field.Type.Kind() != reflect.Pointer && field.Type != reflect.TypeFor[jsontext.Value]() {
				return fmt.Errorf("`%s` is null", name)
			}
			continue
		}
		fallback, optional := field.Tag.Lookup("default")
		if fallback != "" {
			if err := json.Unmarshal([]byte(fallback), v.FieldByIndex(field.Index).Addr().Interface()); err != nil {
				return err
			}
		}
		if !optional && field.Type.Kind() != reflect.Pointer {
			return missingField(name)
		}
	}
	return nil
}

func missingField(name string) error { return fmt.Errorf("missing field `%s`", name) }

// badParams is the error for parameters that are not right, with what is
// wrong in its detail, in terms of the JSON and not of Go types.
func badParams(err error) error {
	detail, where := "", jsontext.Pointer("")
	for detail == "" {
		e, ok := errors.AsType[*json.SemanticError](err)
		switch {
		case !ok:
			detail = err.Error()
			if e, ok := errors.AsType[*apperr.Error](err); ok && e.Detail != "" {
				detail = e.Detail
			}
		case e.Err == nil:
			where = cmp.Or(where, e.JSONPointer)
			detail = "unexpected " + e.JSONKind.String()
		default:
			where = cmp.Or(where, e.JSONPointer)
			err = e.Err
		}
	}
	if where != "" {
		detail += " at " + string(where)
	}
	return apperr.NewInvalid("Invalid request.").WithDetail(detail)
}
