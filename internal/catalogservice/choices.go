package catalogservice

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
)

func normalizeChoiceInputs(inputs []ChoiceGroupInput, productID catalog.ID) ([]ChoiceGroup, error) {
	if len(inputs) > 32 {
		return nil, ErrInvalidCommand
	}
	groups := make([]ChoiceGroup, 0, len(inputs))
	seenGroups := map[string]bool{}
	for _, input := range inputs {
		name, err := catalog.NormalizeName(input.Name)
		if err != nil || seenGroups[strings.ToLower(name)] || input.MinSelections < 0 || input.MaxSelections < 1 || input.MaxSelections > 32 || input.MinSelections > input.MaxSelections || len(input.Options) == 0 || input.MaxSelections > len(input.Options) {
			return nil, ErrInvalidCommand
		}
		seenGroups[strings.ToLower(name)] = true
		groupID, err := catalog.NewID()
		if err != nil {
			return nil, ErrIdentifierGeneration
		}
		group := ChoiceGroup{ID: groupID, ProductID: productID, Name: name, MinSelections: input.MinSelections, MaxSelections: input.MaxSelections, IsActive: true, Version: 1}
		seenOptions := map[string]bool{}
		defaults := 0
		for _, optionInput := range input.Options {
			optionName, err := catalog.NormalizeName(optionInput.Name)
			if err != nil || seenOptions[strings.ToLower(optionName)] {
				return nil, ErrInvalidCommand
			}
			seenOptions[strings.ToLower(optionName)] = true
			optionID, err := catalog.NewID()
			if err != nil {
				return nil, ErrIdentifierGeneration
			}
			if optionInput.Default {
				defaults++
			}
			group.Options = append(group.Options, ChoiceOption{ID: optionID, GroupID: group.ID, Name: optionName, PriceDeltaMinor: optionInput.PriceDeltaMinor, IsActive: true, IsDefault: optionInput.Default, Version: 1})
		}
		if defaults != 0 && (defaults < group.MinSelections || defaults > group.MaxSelections) {
			return nil, ErrInvalidCommand
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func readChoiceGroups(ctx context.Context, tx *sql.Tx, productID catalog.ID, includeArchived bool) ([]ChoiceGroup, error) {
	query := `SELECT g.id,g.product_id,g.name,g.min_selections,g.max_selections,g.is_active,g.version FROM product_choice_groups g`
	args := []any{}
	where := []string{}
	if productID != "" {
		where = append(where, `g.product_id=?`)
		args = append(args, productID)
	}
	if !includeArchived {
		query += ` JOIN products p ON p.id=g.product_id JOIN categories c ON c.id=p.category_id`
		where = append(where, `g.is_active=1`, `p.is_active=1`, `c.is_active=1`)
	}
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY g.product_id,g.id`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, storageError(ctx)
	}
	groups := []ChoiceGroup{}
	for rows.Next() {
		var group ChoiceGroup
		var active int
		if err := rows.Scan(&group.ID, &group.ProductID, &group.Name, &group.MinSelections, &group.MaxSelections, &active, &group.Version); err != nil {
			rows.Close()
			return nil, storageError(ctx)
		}
		group.IsActive = active == 1
		group.Options = []ChoiceOption{}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, storageError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, storageError(ctx)
	}
	for index := range groups {
		optionQuery := `SELECT id,group_id,name,price_delta_minor,is_active,is_default,version FROM product_choice_options WHERE group_id=?`
		if !includeArchived {
			optionQuery += ` AND is_active=1`
		}
		optionQuery += ` ORDER BY id`
		optionRows, err := tx.QueryContext(ctx, optionQuery, groups[index].ID)
		if err != nil {
			return nil, storageError(ctx)
		}
		for optionRows.Next() {
			var option ChoiceOption
			var active, defaultValue int
			if err := optionRows.Scan(&option.ID, &option.GroupID, &option.Name, &option.PriceDeltaMinor, &active, &defaultValue, &option.Version); err != nil {
				optionRows.Close()
				return nil, storageError(ctx)
			}
			option.IsActive, option.IsDefault = active == 1, defaultValue == 1
			groups[index].Options = append(groups[index].Options, option)
		}
		if err := optionRows.Err(); err != nil {
			optionRows.Close()
			return nil, storageError(ctx)
		}
		if err := optionRows.Close(); err != nil {
			return nil, storageError(ctx)
		}
	}
	return groups, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
