package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrBindingNotFound     = errors.New("product supplier binding not found")
	ErrInvalidWarrantyTier = errors.New("invalid warranty_tier")
	ErrInvalidBinding      = errors.New("invalid product supplier binding")
)

// AllowedWarrantyTiers enumerates all canonical warranty_tier values used across
// products.warranty_type and product_supplier_bindings.warranty_tier.
var AllowedWarrantyTiers = map[string]bool{
	"first_login": true,
	"full_period": true,
	"redeem_code": true,
	"custom":      true,
	"none":        true,
}

// NormalizeWarrantyTier trims and lowercases raw and checks AllowedWarrantyTiers.
// Empty strings return ("", false).
func NormalizeWarrantyTier(raw string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return "", false
	}
	if AllowedWarrantyTiers[norm] {
		return norm, true
	}
	return "", false
}

// NormalizeDeliveryMethod trims and lowercases raw, collapsing "instant" and "auto"
// to "auto" while keeping distinct methods ("card", "key", "code", "account",
// "email", "email_activation", "manual") strictly distinct.
func NormalizeDeliveryMethod(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "instant", "auto":
		return "auto"
	default:
		return norm
	}
}

// ResolveProductCanonicalSpec determines the canonical (warrantyTier, deliveryMethod)
// required for strict supplier equivalence matching on a product.
func ResolveProductCanonicalSpec(product *Product, bindings []ProductSupplierBinding) (warrantyTier, deliveryMethod string) {
	warrantyTier = "first_login"
	if product != nil {
		if wt, ok := NormalizeWarrantyTier(product.WarrantyType); ok {
			warrantyTier = wt
		}
		if strings.TrimSpace(product.DeliveryMethod) != "" {
			deliveryMethod = NormalizeDeliveryMethod(product.DeliveryMethod)
		}
	}
	if deliveryMethod == "" {
		var best *ProductSupplierBinding
		for i := range bindings {
			b := &bindings[i]
			if !b.Enabled || !b.Verified {
				continue
			}
			if strings.TrimSpace(b.DeliveryMethod) == "" {
				continue
			}
			if best == nil || b.Priority < best.Priority || (b.Priority == best.Priority && b.ID < best.ID) {
				best = b
			}
		}
		if best != nil {
			deliveryMethod = NormalizeDeliveryMethod(best.DeliveryMethod)
		}
	}
	if deliveryMethod == "" {
		deliveryMethod = "auto"
	}
	return warrantyTier, deliveryMethod
}

// ProductSupplierBindingPatch represents partial updates to a ProductSupplierBinding.
type ProductSupplierBindingPatch struct {
	SupplierID         *int64
	UpstreamSKU        *string
	SupplierParamsJSON *string
	Priority           *int
	WarrantyTier       *string
	DeliveryMethod     *string
	Enabled            *bool
	Verified           *bool
	LastCostCNY        *float64
	ClearLastCostCNY   bool
	LastStock          *int
	ClearLastStock     bool
	LastCheckedAt      *time.Time
	LastError          *string
}

const bindingSelectCols = `
	id, product_id, supplier_id, upstream_sku, supplier_params_json,
	priority, warranty_tier, delivery_method, enabled, verified,
	last_cost_cny, last_stock, last_checked_at, last_error,
	created_at, updated_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProductSupplierBinding(s rowScanner) (ProductSupplierBinding, error) {
	var (
		b             ProductSupplierBinding
		lastCost      sql.NullFloat64
		lastStock     sql.NullInt64
		lastCheckedAt sql.NullString
		createdAt     sql.NullString
		updatedAt     sql.NullString
	)
	if err := s.Scan(
		&b.ID,
		&b.ProductID,
		&b.SupplierID,
		&b.UpstreamSKU,
		&b.SupplierParamsJSON,
		&b.Priority,
		&b.WarrantyTier,
		&b.DeliveryMethod,
		&b.Enabled,
		&b.Verified,
		&lastCost,
		&lastStock,
		&lastCheckedAt,
		&b.LastError,
		&createdAt,
		&updatedAt,
	); err != nil {
		return ProductSupplierBinding{}, err
	}
	if lastCost.Valid {
		v := lastCost.Float64
		b.LastCostCNY = &v
	}
	if lastStock.Valid {
		v := int(lastStock.Int64)
		b.LastStock = &v
	}
	if ts, err := ParseNullUTCTime(lastCheckedAt); err == nil {
		b.LastCheckedAt = ts
	}
	if ts, err := ParseNullUTCTime(createdAt); err == nil && ts != nil {
		b.CreatedAt = *ts
	}
	if ts, err := ParseNullUTCTime(updatedAt); err == nil && ts != nil {
		b.UpdatedAt = *ts
	}
	return b, nil
}

// ListProductSupplierBindings returns all bindings for a product ordered by priority ASC, id ASC.
func (s *Store) ListProductSupplierBindings(ctx context.Context, productID int64) ([]ProductSupplierBinding, error) {
	if s == nil || s.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if s.DB != nil {
		if err := EnsureP2Migrations(ctx, s.DB); err != nil {
			return nil, fmt.Errorf("ensure p2 migrations: %w", err)
		}
	}
	if productID <= 0 {
		return []ProductSupplierBinding{}, nil
	}

	rows, err := s.Reader().QueryContext(ctx, `
		SELECT `+bindingSelectCols+`
		FROM product_supplier_bindings
		WHERE product_id = ?
		ORDER BY priority ASC, id ASC
	`, productID)
	if err != nil {
		return nil, fmt.Errorf("query product_supplier_bindings: %w", err)
	}
	defer rows.Close()

	out := make([]ProductSupplierBinding, 0)
	for rows.Next() {
		b, err := scanProductSupplierBinding(rows)
		if err != nil {
			return nil, fmt.Errorf("scan product_supplier_binding: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate product_supplier_bindings: %w", err)
	}
	return out, nil
}

// ListProductSupplierBindingsBatch loads bindings for multiple product IDs in batched queries.
func (s *Store) ListProductSupplierBindingsBatch(ctx context.Context, productIDs []int64) (map[int64][]ProductSupplierBinding, error) {
	if s == nil || s.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if s.DB != nil {
		if err := EnsureP2Migrations(ctx, s.DB); err != nil {
			return nil, fmt.Errorf("ensure p2 migrations: %w", err)
		}
	}

	seen := make(map[int64]struct{}, len(productIDs))
	unique := make([]int64, 0, len(productIDs))
	for _, id := range productIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	out := make(map[int64][]ProductSupplierBinding, len(unique))
	if len(unique) == 0 {
		return out, nil
	}

	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := start + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}

		query := `
			SELECT ` + bindingSelectCols + `
			FROM product_supplier_bindings
			WHERE product_id IN (` + placeholders + `)
			ORDER BY product_id ASC, priority ASC, id ASC
		`
		rows, err := s.Reader().QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("query batch product_supplier_bindings: %w", err)
		}
		for rows.Next() {
			b, scanErr := scanProductSupplierBinding(rows)
			if scanErr != nil {
				rows.Close()
				return nil, fmt.Errorf("scan batch product_supplier_binding: %w", scanErr)
			}
			out[b.ProductID] = append(out[b.ProductID], b)
		}
		if iterErr := rows.Err(); iterErr != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate batch product_supplier_bindings: %w", iterErr)
		}
		rows.Close()
	}

	return out, nil
}

// GetProductSupplierBinding fetches a single binding by ID.
func (s *Store) GetProductSupplierBinding(ctx context.Context, id int64) (*ProductSupplierBinding, error) {
	if s == nil || s.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if s.DB != nil {
		if err := EnsureP2Migrations(ctx, s.DB); err != nil {
			return nil, fmt.Errorf("ensure p2 migrations: %w", err)
		}
	}
	if id <= 0 {
		return nil, fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}

	row := s.Reader().QueryRowContext(ctx, `
		SELECT `+bindingSelectCols+`
		FROM product_supplier_bindings
		WHERE id = ?
	`, id)
	b, err := scanProductSupplierBinding(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
		}
		return nil, fmt.Errorf("query product_supplier_binding %d: %w", id, err)
	}
	return &b, nil
}

// CreateProductSupplierBinding validates and inserts a new product-supplier binding.
// Empty warranty_tier/delivery_method fall back to the parent product's canonical spec;
// explicit invalid warranty_tier returns ErrInvalidWarrantyTier.
func (s *Store) CreateProductSupplierBinding(ctx context.Context, b ProductSupplierBinding) (*ProductSupplierBinding, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return nil, fmt.Errorf("ensure p2 migrations: %w", err)
	}

	if b.ProductID <= 0 {
		return nil, fmt.Errorf("%w: product_id must be positive", ErrInvalidBinding)
	}
	if b.SupplierID <= 0 {
		return nil, fmt.Errorf("%w: supplier_id must be positive", ErrInvalidBinding)
	}
	b.UpstreamSKU = strings.TrimSpace(b.UpstreamSKU)
	if b.UpstreamSKU == "" {
		return nil, fmt.Errorf("%w: upstream_sku is required", ErrInvalidBinding)
	}
	if b.Priority <= 0 {
		b.Priority = 100
	}
	b.SupplierParamsJSON = strings.TrimSpace(b.SupplierParamsJSON)
	if b.SupplierParamsJSON == "" {
		b.SupplierParamsJSON = "{}"
	}

	// Validate or resolve canonical warranty_tier and delivery_method.
	if strings.TrimSpace(b.WarrantyTier) != "" {
		wt, ok := NormalizeWarrantyTier(b.WarrantyTier)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidWarrantyTier, b.WarrantyTier)
		}
		b.WarrantyTier = wt
	}
	b.DeliveryMethod = NormalizeDeliveryMethod(b.DeliveryMethod)

	if b.WarrantyTier == "" || b.DeliveryMethod == "" {
		var prod Product
		var dmNull sql.NullString
		err := s.Reader().QueryRowContext(ctx, `
			SELECT id, COALESCE(warranty_type, ''), COALESCE(delivery_method, '')
			FROM products WHERE id = ?
		`, b.ProductID).Scan(&prod.ID, &prod.WarrantyType, &dmNull)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%w: product %d not found", ErrInvalidBinding, b.ProductID)
			}
			return nil, fmt.Errorf("load product %d for binding defaults: %w", b.ProductID, err)
		}
		prod.DeliveryMethod = dmNull.String
		existingBindings, listErr := s.ListProductSupplierBindings(ctx, b.ProductID)
		if listErr != nil {
			return nil, listErr
		}
		defWT, defDM := ResolveProductCanonicalSpec(&prod, existingBindings)
		if b.WarrantyTier == "" {
			b.WarrantyTier = defWT
		}
		if b.DeliveryMethod == "" {
			b.DeliveryMethod = defDM
		}
	}

	nowStr := FormatUTCTime(NowUTC())
	checkedStr := FormatUTCTimePtr(b.LastCheckedAt)

	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO product_supplier_bindings (
			product_id, supplier_id, upstream_sku, supplier_params_json,
			priority, warranty_tier, delivery_method, enabled, verified,
			last_cost_cny, last_stock, last_checked_at, last_error,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		b.ProductID,
		b.SupplierID,
		b.UpstreamSKU,
		b.SupplierParamsJSON,
		b.Priority,
		b.WarrantyTier,
		b.DeliveryMethod,
		b.Enabled,
		b.Verified,
		b.LastCostCNY,
		b.LastStock,
		checkedStr,
		b.LastError,
		nowStr,
		nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("insert product_supplier_binding: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("last insert id product_supplier_binding: %w", err)
	}
	return s.GetProductSupplierBinding(ctx, id)
}

// UpdateProductSupplierBinding applies a partial update to an existing binding and returns the updated row.
func (s *Store) UpdateProductSupplierBinding(ctx context.Context, id int64, patch ProductSupplierBindingPatch) (*ProductSupplierBinding, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return nil, fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if id <= 0 {
		return nil, fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}

	sets := make([]string, 0, 12)
	args := make([]any, 0, 13)

	if patch.SupplierID != nil {
		if *patch.SupplierID <= 0 {
			return nil, fmt.Errorf("%w: supplier_id must be positive", ErrInvalidBinding)
		}
		sets = append(sets, "supplier_id = ?")
		args = append(args, *patch.SupplierID)
	}
	if patch.UpstreamSKU != nil {
		sku := strings.TrimSpace(*patch.UpstreamSKU)
		if sku == "" {
			return nil, fmt.Errorf("%w: upstream_sku cannot be empty", ErrInvalidBinding)
		}
		sets = append(sets, "upstream_sku = ?")
		args = append(args, sku)
	}
	if patch.SupplierParamsJSON != nil {
		params := strings.TrimSpace(*patch.SupplierParamsJSON)
		if params == "" {
			params = "{}"
		}
		sets = append(sets, "supplier_params_json = ?")
		args = append(args, params)
	}
	if patch.Priority != nil {
		sets = append(sets, "priority = ?")
		args = append(args, *patch.Priority)
	}
	if patch.WarrantyTier != nil {
		wt, ok := NormalizeWarrantyTier(*patch.WarrantyTier)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidWarrantyTier, *patch.WarrantyTier)
		}
		sets = append(sets, "warranty_tier = ?")
		args = append(args, wt)
	}
	if patch.DeliveryMethod != nil {
		dm := NormalizeDeliveryMethod(*patch.DeliveryMethod)
		if dm == "" {
			return nil, fmt.Errorf("%w: delivery_method cannot be empty", ErrInvalidBinding)
		}
		sets = append(sets, "delivery_method = ?")
		args = append(args, dm)
	}
	if patch.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, *patch.Enabled)
	}
	if patch.Verified != nil {
		sets = append(sets, "verified = ?")
		args = append(args, *patch.Verified)
	}
	if patch.ClearLastCostCNY {
		sets = append(sets, "last_cost_cny = NULL")
	} else if patch.LastCostCNY != nil {
		sets = append(sets, "last_cost_cny = ?")
		args = append(args, *patch.LastCostCNY)
	}
	if patch.ClearLastStock {
		sets = append(sets, "last_stock = NULL")
	} else if patch.LastStock != nil {
		sets = append(sets, "last_stock = ?")
		args = append(args, *patch.LastStock)
	}
	if patch.LastCheckedAt != nil {
		sets = append(sets, "last_checked_at = ?")
		args = append(args, FormatUTCTime(*patch.LastCheckedAt))
	}
	if patch.LastError != nil {
		sets = append(sets, "last_error = ?")
		args = append(args, *patch.LastError)
	}

	if len(sets) == 0 {
		return s.GetProductSupplierBinding(ctx, id)
	}

	sets = append(sets, "updated_at = ?")
	args = append(args, FormatUTCTime(NowUTC()), id)

	res, err := s.DB.ExecContext(ctx, `UPDATE product_supplier_bindings SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("update product_supplier_binding %d: %w", id, err)
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("rows affected update product_supplier_binding %d: %w", id, err)
	}
	if rowsAffected == 0 {
		return nil, fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}
	return s.GetProductSupplierBinding(ctx, id)
}

// DeleteProductSupplierBinding deletes a binding by ID.
func (s *Store) DeleteProductSupplierBinding(ctx context.Context, id int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if id <= 0 {
		return fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}

	res, err := s.DB.ExecContext(ctx, `DELETE FROM product_supplier_bindings WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete product_supplier_binding %d: %w", id, err)
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected delete product_supplier_binding %d: %w", id, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}
	return nil
}

// UpdateProductSupplierBindingProbe records the latest probe telemetry (and optional verified flag)
// for a binding.
func (s *Store) UpdateProductSupplierBindingProbe(
	ctx context.Context,
	id int64,
	costCNY *float64,
	stock *int,
	checkedAt time.Time,
	lastErr string,
	verified *bool,
) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if id <= 0 {
		return fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}
	if checkedAt.IsZero() {
		checkedAt = NowUTC()
	}

	nowStr := FormatUTCTime(NowUTC())
	checkedStr := FormatUTCTime(checkedAt)

	var (
		res sql.Result
		err error
	)
	if verified != nil {
		res, err = s.DB.ExecContext(ctx, `
			UPDATE product_supplier_bindings
			SET last_cost_cny = ?,
			    last_stock = ?,
			    last_checked_at = ?,
			    last_error = ?,
			    verified = ?,
			    updated_at = ?
			WHERE id = ?
		`, costCNY, stock, checkedStr, lastErr, *verified, nowStr, id)
	} else {
		res, err = s.DB.ExecContext(ctx, `
			UPDATE product_supplier_bindings
			SET last_cost_cny = ?,
			    last_stock = ?,
			    last_checked_at = ?,
			    last_error = ?,
			    updated_at = ?
			WHERE id = ?
		`, costCNY, stock, checkedStr, lastErr, nowStr, id)
	}
	if err != nil {
		return fmt.Errorf("update probe product_supplier_binding %d: %w", id, err)
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected probe product_supplier_binding %d: %w", id, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("%w: %w", ErrBindingNotFound, sql.ErrNoRows)
	}
	return nil
}

// EnsurePrimaryBindingFromProduct keeps product_supplier_bindings synchronized when
// legacy products.(supplier_id, upstream_sku) is created, replaced, or cleared:
//   - If supplier_id is NULL/<=0 or upstream_sku is empty: disables prior primary (priority <= 1) bindings.
//   - If supplier_id > 0 and upstream_sku != "": demotes/disables any prior primary (priority <= 1)
//     binding for a different (supplier_id, upstream_sku) pair, and upserts the new primary with
//     priority=1, enabled=1, verified=1.
func (s *Store) EnsurePrimaryBindingFromProduct(ctx context.Context, productID int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if productID <= 0 {
		return fmt.Errorf("invalid product_id %d", productID)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ensure primary binding tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		supID        sql.NullInt64
		upstreamSKU  string
		paramsJSON   string
		warrantyType string
		delivMethod  string
		costCNY      sql.NullFloat64
		stock        sql.NullInt64
		checkedAt    sql.NullString
	)
	err = tx.QueryRowContext(ctx, `
		SELECT supplier_id,
		       COALESCE(upstream_sku, ''),
		       COALESCE(supplier_params_json, '{}'),
		       COALESCE(warranty_type, ''),
		       COALESCE(delivery_method, ''),
		       upstream_cost_cny,
		       upstream_stock,
		       upstream_checked_at
		FROM products
		WHERE id = ?
	`, productID).Scan(&supID, &upstreamSKU, &paramsJSON, &warrantyType, &delivMethod, &costCNY, &stock, &checkedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("product %d not found: %w", productID, sql.ErrNoRows)
		}
		return fmt.Errorf("load product %d: %w", productID, err)
	}

	nowStr := FormatUTCTime(NowUTC())
	sku := strings.TrimSpace(upstreamSKU)
	if !supID.Valid || supID.Int64 <= 0 || sku == "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE product_supplier_bindings
			SET enabled = 0, updated_at = ?
			WHERE product_id = ? AND priority <= 1 AND enabled = 1
		`, nowStr, productID); err != nil {
			return fmt.Errorf("disable cleared primary binding for product %d: %w", productID, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit ensure primary binding tx: %w", err)
		}
		return nil
	}

	var supExists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM suppliers WHERE id = ?`, supID.Int64).Scan(&supExists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("supplier %d not found: %w", supID.Int64, sql.ErrNoRows)
		}
		return fmt.Errorf("check supplier %d: %w", supID.Int64, err)
	}

	// Demote and disable prior primary bindings pointing to a different (supplier_id, upstream_sku).
	if _, err := tx.ExecContext(ctx, `
		UPDATE product_supplier_bindings
		SET enabled = 0,
		    priority = CASE WHEN priority <= 1 THEN 100 ELSE priority END,
		    updated_at = ?
		WHERE product_id = ?
		  AND (supplier_id != ? OR upstream_sku != ?)
		  AND priority <= 1
	`, nowStr, productID, supID.Int64, sku); err != nil {
		return fmt.Errorf("demote prior primary binding for product %d: %w", productID, err)
	}

	trimmedParams := strings.TrimSpace(paramsJSON)
	if trimmedParams == "" {
		trimmedParams = "{}"
	}
	wt, ok := NormalizeWarrantyTier(warrantyType)
	if !ok {
		wt = "first_login"
	}
	explicitDM := NormalizeDeliveryMethod(delivMethod)
	insertDM := explicitDM
	if insertDM == "" {
		insertDM = "auto"
	}

	var costPtr *float64
	if costCNY.Valid {
		v := costCNY.Float64
		costPtr = &v
	}
	var stockPtr *int
	if stock.Valid {
		v := int(stock.Int64)
		stockPtr = &v
	}
	var checkedPtr *string
	if checkedAt.Valid && strings.TrimSpace(checkedAt.String) != "" {
		v := checkedAt.String
		checkedPtr = &v
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO product_supplier_bindings (
			product_id, supplier_id, upstream_sku, supplier_params_json,
			priority, warranty_tier, delivery_method, enabled, verified,
			last_cost_cny, last_stock, last_checked_at, last_error,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, 1, ?, ?, 1, 1, ?, ?, ?, '', ?, ?)
		ON CONFLICT(product_id, supplier_id, upstream_sku) DO UPDATE SET
			supplier_params_json = excluded.supplier_params_json,
			priority = 1,
			warranty_tier = excluded.warranty_tier,
			delivery_method = CASE
				WHEN ? != '' THEN excluded.delivery_method
				ELSE COALESCE(NULLIF(TRIM(product_supplier_bindings.delivery_method), ''), 'auto')
			END,
			enabled = 1,
			verified = 1,
			last_cost_cny = COALESCE(excluded.last_cost_cny, product_supplier_bindings.last_cost_cny),
			last_stock = COALESCE(excluded.last_stock, product_supplier_bindings.last_stock),
			last_checked_at = COALESCE(excluded.last_checked_at, product_supplier_bindings.last_checked_at),
			updated_at = excluded.updated_at
	`,
		productID, supID.Int64, sku, trimmedParams,
		wt, insertDM,
		costPtr, stockPtr, checkedPtr,
		nowStr, nowStr,
		explicitDM,
	); err != nil {
		return fmt.Errorf("upsert primary binding for product %d: %w", productID, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit ensure primary binding tx: %w", err)
	}
	return nil
}

// SyncPrimaryBindingToProduct selects the active primary binding for productID
// (enabled=1 AND verified=1 first, falling back to enabled=1, ordered by priority ASC, id ASC)
// and syncs it back to products.(supplier_id, upstream_sku, upstream_cost_cny, upstream_stock, upstream_checked_at),
// or clears products.(supplier_id, upstream_sku) when no enabled binding remains.
func (s *Store) SyncPrimaryBindingToProduct(ctx context.Context, productID int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("store is nil")
	}
	if err := EnsureP2Migrations(ctx, s.DB); err != nil {
		return fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if productID <= 0 {
		return fmt.Errorf("invalid product_id %d", productID)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sync primary binding tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var curSupID sql.NullInt64
	var curSKU string
	err = tx.QueryRowContext(ctx, `
		SELECT supplier_id, COALESCE(upstream_sku, '')
		FROM products
		WHERE id = ?
	`, productID).Scan(&curSupID, &curSKU)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("product %d not found: %w", productID, sql.ErrNoRows)
		}
		return fmt.Errorf("load product %d: %w", productID, err)
	}

	nowStr := FormatUTCTime(NowUTC())
	row := tx.QueryRowContext(ctx, `
		SELECT `+bindingSelectCols+`
		FROM product_supplier_bindings
		WHERE product_id = ? AND enabled = 1
		ORDER BY CASE WHEN verified = 1 THEN 0 ELSE 1 END ASC, priority ASC, id ASC
		LIMIT 1
	`, productID)
	primary, err := scanProductSupplierBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE products
			SET supplier_id = NULL,
			    upstream_sku = '',
			    upstream_cost_cny = NULL,
			    upstream_stock = NULL,
			    upstream_checked_at = NULL,
			    updated_at = ?
			WHERE id = ?
		`, nowStr, productID); uErr != nil {
			return fmt.Errorf("clear legacy supplier on product %d: %w", productID, uErr)
		}
		if cErr := tx.Commit(); cErr != nil {
			return fmt.Errorf("commit sync primary binding tx: %w", cErr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("query primary binding for product %d: %w", productID, err)
	}

	sameSource := curSupID.Valid && curSupID.Int64 == primary.SupplierID && strings.TrimSpace(curSKU) == primary.UpstreamSKU
	checkedStr := FormatUTCTimePtr(primary.LastCheckedAt)

	if sameSource {
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE products
			SET supplier_id = ?,
			    upstream_sku = ?,
			    upstream_cost_cny = COALESCE(?, upstream_cost_cny),
			    upstream_stock = COALESCE(?, upstream_stock),
			    upstream_checked_at = COALESCE(?, upstream_checked_at),
			    updated_at = ?
			WHERE id = ?
		`, primary.SupplierID, primary.UpstreamSKU, primary.LastCostCNY, primary.LastStock, checkedStr, nowStr, productID); uErr != nil {
			return fmt.Errorf("sync same primary binding to product %d: %w", productID, uErr)
		}
	} else {
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE products
			SET supplier_id = ?,
			    upstream_sku = ?,
			    upstream_cost_cny = ?,
			    upstream_stock = ?,
			    upstream_checked_at = ?,
			    updated_at = ?
			WHERE id = ?
		`, primary.SupplierID, primary.UpstreamSKU, primary.LastCostCNY, primary.LastStock, checkedStr, nowStr, productID); uErr != nil {
			return fmt.Errorf("sync new primary binding to product %d: %w", productID, uErr)
		}
	}

	if cErr := tx.Commit(); cErr != nil {
		return fmt.Errorf("commit sync primary binding tx: %w", cErr)
	}
	return nil
}
