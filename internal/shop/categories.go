package shop

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// CatTaxonomy is the taxonomy product categories use in the terms table. It
// is separate from the blog's "category", so shop and blog lists never mix.
const CatTaxonomy = "product_cat"

// Limits that keep category lists usable.
const (
	maxCategoryDepth     = 3
	maxProductCategories = 10
)

// Category groups products. Count is the number of published products in it or
// in any category beneath it.
type Category struct {
	ID          int64  `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ParentID    int64  `json:"parent_id,omitempty"`
	Count       int    `json:"count"`
}

// Categories lists every product category, ordered by name.
func (s *Service) Categories(ctx context.Context) ([]Category, error) {
	return loadCategories(ctx, s.db.R)
}

func loadCategories(ctx context.Context, q queryer) ([]Category, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, slug, name, description, COALESCE(parent_id, 0) FROM terms WHERE taxonomy = ? ORDER BY name COLLATE NOCASE, id`, CatTaxonomy)
	if err != nil {
		return nil, err
	}
	var out []Category
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Slug, &c.Name, &c.Description, &c.ParentID); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Published products per category, rolled up into the parents.
	prows, err := q.QueryContext(ctx, `SELECT et.term_id, et.entry_id FROM entry_terms et
		JOIN terms t ON t.id = et.term_id AND t.taxonomy = ?
		JOIN shop_products p ON p.entry_id = et.entry_id
		JOIN entries e ON e.id = et.entry_id AND e.status = 'published'`, CatTaxonomy)
	if err != nil {
		return nil, err
	}
	defer prows.Close()
	direct := map[int64][]int64{}
	for prows.Next() {
		var term, entry int64
		if err := prows.Scan(&term, &entry); err != nil {
			return nil, err
		}
		direct[term] = append(direct[term], entry)
	}
	if err := prows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		seen := map[int64]bool{}
		for _, id := range descendants(out, out[i].ID) {
			for _, e := range direct[id] {
				seen[e] = true
			}
		}
		out[i].Count = len(seen)
	}
	return out, nil
}

// descendants returns a category's id and the ids of everything beneath it.
func descendants(all []Category, id int64) []int64 {
	ids := []int64{id}
	for i := 0; i < len(ids) && len(ids) < 500; i++ {
		for _, c := range all {
			if c.ParentID == ids[i] {
				ids = append(ids, c.ID)
			}
		}
	}
	return ids
}

// CategoryBySlug finds one category, with its product count.
func (s *Service) CategoryBySlug(ctx context.Context, slug string) (*Category, error) {
	all, err := s.Categories(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Slug == slug {
			return &all[i], nil
		}
	}
	return nil, ErrNotFound
}

// SaveCategory creates a category (ID 0) or changes one, and returns its id.
// A blank slug comes from the name. The parent may not be the category itself
// or one of its descendants, and nesting stops after three levels.
func (s *Service) SaveCategory(ctx context.Context, c Category) (int64, error) {
	c.Name = strings.TrimSpace(c.Name)
	c.Description = strings.TrimSpace(c.Description)
	if c.Name == "" || len(c.Name) > 120 {
		return 0, invalid("a category needs a name of up to 120 characters")
	}
	if len(c.Description) > 2000 {
		return 0, invalid("the description can be up to 2000 characters")
	}
	c.Slug = content.Slugify(firstNonBlank(c.Slug, c.Name))
	if c.Slug == "" || len(c.Slug) > 100 {
		return 0, invalid("the slug must have letters or digits and be up to 100 characters")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		all, err := loadCategories(ctx, tx)
		if err != nil {
			return err
		}
		byID := map[int64]Category{}
		for _, o := range all {
			byID[o.ID] = o
			if o.Slug == c.Slug && o.ID != c.ID {
				return invalid("another category already uses the slug %q", c.Slug)
			}
		}
		if c.ID != 0 {
			if _, ok := byID[c.ID]; !ok {
				return ErrNotFound
			}
		}
		if c.ParentID != 0 {
			if _, ok := byID[c.ParentID]; !ok {
				return invalid("the parent category does not exist")
			}
			if c.ID != 0 {
				for _, d := range descendants(all, c.ID) {
					if d == c.ParentID {
						return invalid("a category cannot sit under itself")
					}
				}
			}
			depth := 1 // the category's own level
			for p := c.ParentID; p != 0 && depth <= maxCategoryDepth; p = byID[p].ParentID {
				depth++
			}
			if c.ID != 0 {
				depth += subtreeHeight(all, c.ID) - 1
			}
			if depth > maxCategoryDepth {
				return invalid("categories can be nested %d levels deep at most", maxCategoryDepth)
			}
		}
		parent := any(nil)
		if c.ParentID != 0 {
			parent = c.ParentID
		}
		if c.ID == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO terms (taxonomy, slug, name, description, parent_id) VALUES (?, ?, ?, ?, ?)`,
				CatTaxonomy, c.Slug, c.Name, c.Description, parent)
			if err != nil {
				return err
			}
			c.ID, _ = res.LastInsertId()
		} else if _, err := tx.ExecContext(ctx, `UPDATE terms SET slug = ?, name = ?, description = ?, parent_id = ? WHERE id = ? AND taxonomy = ?`,
			c.Slug, c.Name, c.Description, parent, c.ID, CatTaxonomy); err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
	return c.ID, err
}

// subtreeHeight is how many levels a category's own subtree has, itself included.
func subtreeHeight(all []Category, id int64) int {
	h := 1
	for _, c := range all {
		if c.ParentID == id {
			if d := 1 + subtreeHeight(all, c.ID); d > h {
				h = d
			}
		}
	}
	return h
}

// DeleteCategory removes a category. Its products stay, just without it, and
// its subcategories move up one level.
func (s *Service) DeleteCategory(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var parent sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT parent_id FROM terms WHERE id = ? AND taxonomy = ?`, id, CatTaxonomy).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE terms SET parent_id = ? WHERE parent_id = ? AND taxonomy = ?`, nullable(parent), id, CatTaxonomy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM terms WHERE id = ? AND taxonomy = ?`, id, CatTaxonomy); err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
}

func nullable(n sql.NullInt64) any {
	if n.Valid && n.Int64 != 0 {
		return n.Int64
	}
	return nil
}

// ProductCategories lists the categories a product is in, primary first.
func (s *Service) ProductCategories(ctx context.Context, entryID int64) ([]Category, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT t.id, t.slug, t.name, t.description, COALESCE(t.parent_id, 0)
		FROM entry_terms et JOIN terms t ON t.id = et.term_id
		WHERE et.entry_id = ? AND t.taxonomy = ? ORDER BY et.position, t.name`, entryID, CatTaxonomy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Category
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Slug, &c.Name, &c.Description, &c.ParentID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetProductCategories replaces a product's categories. Each ref is a slug or
// a name; one that matches nothing creates a new top-level category. The first
// is the primary one. An empty list clears them.
func (s *Service) SetProductCategories(ctx context.Context, entryID int64, refs []string) error {
	var clean []string
	seen := map[string]bool{}
	for _, r := range refs {
		r = strings.TrimSpace(r)
		slug := content.Slugify(r)
		if r == "" || slug == "" || seen[slug] {
			continue
		}
		if len(r) > 120 {
			return invalid("a category name can be up to 120 characters")
		}
		seen[slug] = true
		clean = append(clean, r)
	}
	if len(clean) > maxProductCategories {
		return invalid("a product can be in %d categories at most", maxProductCategories)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM shop_products WHERE entry_id = ?`, entryID).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		all, err := loadCategories(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_terms WHERE entry_id = ? AND term_id IN (SELECT id FROM terms WHERE taxonomy = ?)`, entryID, CatTaxonomy); err != nil {
			return err
		}
		for pos, ref := range clean {
			slug := content.Slugify(ref)
			var id int64
			for _, c := range all {
				if c.Slug == slug || strings.EqualFold(c.Name, ref) {
					id = c.ID
					break
				}
			}
			if id == 0 {
				res, err := tx.ExecContext(ctx, `INSERT INTO terms (taxonomy, slug, name) VALUES (?, ?, ?)`, CatTaxonomy, slug, ref)
				if err != nil {
					return err
				}
				id, _ = res.LastInsertId()
				all = append(all, Category{ID: id, Slug: slug, Name: ref})
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entry_terms (entry_id, term_id, position) VALUES (?, ?, ?)`, entryID, id, pos); err != nil {
				return err
			}
		}
		return bumpRev(ctx, tx)
	})
}

// CategoryNode is a category placed in a display tree; Depth is 0 for top-level.
// CategoryTree orders categories for display: each parent followed by its children.
type CategoryNode struct {
	Category
	Depth int
}

func CategoryTree(all []Category) []CategoryNode {
	byParent := map[int64][]Category{}
	ids := map[int64]bool{}
	for _, c := range all {
		ids[c.ID] = true
	}
	for _, c := range all {
		p := c.ParentID
		if !ids[p] {
			p = 0
		}
		byParent[p] = append(byParent[p], c)
	}
	var out []CategoryNode
	var walk func(parent int64, depth int)
	walk = func(parent int64, depth int) {
		kids := byParent[parent]
		sort.SliceStable(kids, func(i, j int) bool { return strings.ToLower(kids[i].Name) < strings.ToLower(kids[j].Name) })
		for _, c := range kids {
			out = append(out, CategoryNode{c, depth})
			if depth < maxCategoryDepth+1 {
				walk(c.ID, depth+1)
			}
		}
	}
	walk(0, 0)
	return out
}

func firstNonBlank(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
