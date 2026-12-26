package store

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
	"uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/labels"
	"github.com/LowBloat/LowMail/internal/model"
)

// Lists kept as one value next to the settings.
const (
	savedSearchesKey = "savedSearches"
	labelsKey        = "labels"
)

const maxSavedSearches = 100

// SavedSearches of an owner, in the order they were added.
func (s *Store) SavedSearches(owner string) ([]model.SavedSearch, error) {
	list, _, err := s.Value[[]model.SavedSearch](owner, savedSearchesKey)
	return list, err
}

// SaveSearch adds a saved search, or replaces the one with the same id
// (rename).
func (s *Store) SaveSearch(owner string, search model.SavedSearch) (model.SavedSearch, error) {
	search.Name = strings.TrimSpace(search.Name)
	search.Query = strings.TrimSpace(search.Query)
	switch {
	case search.Name == "":
		return search, apperr.NewInvalid("Give the search a name.")
	case utf8.RuneCountInString(search.Name) > 100:
		return search, apperr.NewInvalid("The name is too long.")
	case search.Query == "":
		return search, apperr.NewInvalid("The search is empty.")
	case len(search.Query) > 2000:
		return search, apperr.NewInvalid("The search is too long.")
	}
	err := s.UpdateValue(owner, savedSearchesKey, func(list *[]model.SavedSearch) error {
		name := lower(search.Name)
		for _, other := range *list {
			if other.ID != search.ID && lower(other.Name) == name {
				return apperr.NewInvalid("A saved search with this name already exists.")
			}
		}
		i := slices.IndexFunc(*list, func(l model.SavedSearch) bool { return search.ID != "" && l.ID == search.ID })
		if i >= 0 {
			(*list)[i] = search
			return nil
		}
		if len(*list) >= maxSavedSearches {
			return apperr.NewInvalid(fmt.Sprintf("Keep at most %d saved searches.", maxSavedSearches))
		}
		search.ID = uuid.NewV4().String()
		*list = append(*list, search)
		return nil
	})
	return search, err
}

// DeleteSearch removes a saved search, if it is there.
func (s *Store) DeleteSearch(owner, id string) error {
	return s.UpdateValue(owner, savedSearchesKey, func(list *[]model.SavedSearch) error {
		*list = slices.DeleteFunc(*list, func(l model.SavedSearch) bool { return l.ID == id })
		return nil
	})
}

// Labels of an owner, in the order they were added.
func (s *Store) Labels(owner string) ([]model.Label, error) {
	list, _, err := s.Value[[]model.Label](owner, labelsKey)
	return list, err
}

// SaveLabel adds a label, or renames and recolours the one with the same id
// (its keyword stays). See labels.Prepare.
func (s *Store) SaveLabel(owner string, label model.Label) (model.Label, error) {
	err := s.UpdateValue(owner, labelsKey, func(list *[]model.Label) (err error) {
		if label, err = labels.Prepare(label, *list); err != nil {
			return err
		}
		if i := slices.IndexFunc(*list, func(l model.Label) bool { return l.ID == label.ID }); i >= 0 {
			(*list)[i] = label
		} else {
			*list = append(*list, label)
		}
		return nil
	})
	return label, err
}

// DeleteLabel removes a label's definition and returns it; nil when it was
// not there.
func (s *Store) DeleteLabel(owner, id string) (*model.Label, error) {
	var found *model.Label
	err := s.UpdateValue(owner, labelsKey, func(list *[]model.Label) error {
		if i := slices.IndexFunc(*list, func(l model.Label) bool { return l.ID == id }); i >= 0 {
			found = model.Ptr((*list)[i])
			*list = slices.Delete(*list, i, i+1)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}
