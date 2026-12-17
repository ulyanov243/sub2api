package plus

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/plus/mihomo"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// RoutingAccountRepository is a thin read-side adapter. It keeps the upstream
// AccountRepository contract intact and overlays a plus-owned mihomo route
// when an account is loaded. All existing gateway, quota, OAuth and WebSocket
// callers continue to consume account.Proxy.URL() without being rewritten.
type RoutingAccountRepository struct {
	service.AccountRepository
	db       *sql.DB
	resolver mihomo.NodeProxyResolver
	routeMu  sync.RWMutex
	routes   map[int64]int64
	loaded   time.Time
}

func NewRoutingAccountRepository(base service.AccountRepository, db *sql.DB, resolver mihomo.NodeProxyResolver) service.AccountRepository {
	if base == nil || db == nil || resolver == nil {
		return base
	}
	return &RoutingAccountRepository{AccountRepository: base, db: db, resolver: resolver, routes: make(map[int64]int64)}
}

func (r *RoutingAccountRepository) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	account, err := r.AccountRepository.GetByID(ctx, id)
	if err != nil || account == nil {
		return account, err
	}
	return r.apply(ctx, account)
}

func (r *RoutingAccountRepository) Update(ctx context.Context, account *service.Account) error {
	if account == nil {
		return r.AccountRepository.Update(ctx, account)
	}
	clone := *account
	routes, err := r.loadRoutes(ctx)
	if err != nil {
		return err
	}
	if _, routed := routes[account.ID]; routed {
		original, err := r.AccountRepository.GetByID(ctx, account.ID)
		if err != nil {
			return err
		}
		if original != nil {
			clone.ProxyID = original.ProxyID
			clone.Proxy = original.Proxy
		}
	}
	return r.AccountRepository.Update(ctx, &clone)
}

func (r *RoutingAccountRepository) GetByIDs(ctx context.Context, ids []int64) ([]*service.Account, error) {
	accounts, err := r.AccountRepository.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for index, account := range accounts {
		accounts[index], err = r.apply(ctx, account)
		if err != nil {
			return nil, err
		}
	}
	return accounts, nil
}

func (r *RoutingAccountRepository) GetByCRSAccountID(ctx context.Context, crsID string) (*service.Account, error) {
	account, err := r.AccountRepository.GetByCRSAccountID(ctx, crsID)
	if err != nil || account == nil {
		return account, err
	}
	return r.apply(ctx, account)
}

func (r *RoutingAccountRepository) FindByExtraField(ctx context.Context, key string, value any) ([]service.Account, error) {
	accounts, err := r.AccountRepository.FindByExtraField(ctx, key, value)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) List(ctx context.Context, params pagination.PaginationParams) ([]service.Account, *pagination.PaginationResult, error) {
	accounts, page, err := r.AccountRepository.List(ctx, params)
	if err != nil {
		return nil, page, err
	}
	accounts, err = r.applyValues(ctx, accounts)
	return accounts, page, err
}

func (r *RoutingAccountRepository) ListWithFilters(ctx context.Context, params pagination.PaginationParams, platform, accountType, status, search string, groupID int64, privacyMode string) ([]service.Account, *pagination.PaginationResult, error) {
	accounts, page, err := r.AccountRepository.ListWithFilters(ctx, params, platform, accountType, status, search, groupID, privacyMode)
	if err != nil {
		return nil, page, err
	}
	accounts, err = r.applyValues(ctx, accounts)
	return accounts, page, err
}

func (r *RoutingAccountRepository) ListAllWithFilters(ctx context.Context, platform, accountType, status, search string, groupID int64, privacyMode string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListAllWithFilters(ctx, platform, accountType, status, search, groupID, privacyMode)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListByGroup(ctx context.Context, groupID int64) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListByGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListActive(ctx context.Context) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListByPlatform(ctx, platform)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulable(ctx context.Context) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulable(ctx)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableByGroupID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableByPlatform(ctx, platform)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableByPlatforms(ctx, platforms)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableByGroupIDAndPlatforms(ctx, groupID, platforms)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableUngroupedByPlatform(ctx, platform)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListSchedulableUngroupedByPlatforms(ctx, platforms)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListModelAvailabilityCandidates(ctx context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]service.Account, error) {
	accounts, err := r.AccountRepository.ListModelAvailabilityCandidates(ctx, groupID, platforms, includeGrouped)
	if err != nil {
		return nil, err
	}
	return r.applyValues(ctx, accounts)
}

func (r *RoutingAccountRepository) ListShadowsByParent(ctx context.Context, parentID int64) ([]*service.Account, error) {
	accounts, err := r.AccountRepository.ListShadowsByParent(ctx, parentID)
	if err != nil {
		return nil, err
	}
	for index, account := range accounts {
		accounts[index], err = r.apply(ctx, account)
		if err != nil {
			return nil, err
		}
	}
	return accounts, nil
}

func (r *RoutingAccountRepository) applyValues(ctx context.Context, accounts []service.Account) ([]service.Account, error) {
	for index := range accounts {
		account, err := r.apply(ctx, &accounts[index])
		if err != nil {
			return nil, err
		}
		if account != nil {
			accounts[index] = *account
		}
	}
	return accounts, nil
}

func (r *RoutingAccountRepository) apply(ctx context.Context, account *service.Account) (*service.Account, error) {
	if account == nil {
		return nil, nil
	}
	routes, err := r.loadRoutes(ctx)
	if err != nil {
		return nil, err
	}
	nodeID, routed := routes[account.ID]
	if !routed {
		return account, nil
	}
	proxyURL, err := r.resolver.ResolveNodeProxy(ctx, nodeID)
	if err != nil {
		// A configured route must never silently fall back to the account's
		// previous proxy or direct access. Mark only this in-memory snapshot
		// unavailable so other accounts and the gateway remain healthy.
		clone := *account
		clone.Proxy = nil
		clone.Schedulable = false
		clone.ErrorMessage = "mihomo route unavailable"
		return &clone, nil
	}
	proxy, err := proxyFromURL(proxyURL, account.Proxy)
	if err != nil {
		clone := *account
		clone.Proxy = nil
		clone.Schedulable = false
		clone.ErrorMessage = "mihomo route returned an invalid proxy"
		return &clone, nil
	}
	if account.ProxyID != nil {
		proxy.ID = *account.ProxyID
	}
	clone := *account
	clone.Proxy = proxy
	return &clone, nil
}

func (r *RoutingAccountRepository) loadRoutes(ctx context.Context) (map[int64]int64, error) {
	r.routeMu.RLock()
	if time.Since(r.loaded) < 2*time.Second {
		routes := r.routes
		r.routeMu.RUnlock()
		return routes, nil
	}
	r.routeMu.RUnlock()

	rows, err := r.db.QueryContext(ctx, `
		SELECT account_id, node_id FROM plus_mihomo_account_routes WHERE enabled = TRUE
	`)
	if err != nil {
		return nil, fmt.Errorf("load plus mihomo account routes: %w", err)
	}
	defer rows.Close()
	routes := make(map[int64]int64)
	for rows.Next() {
		var accountID, nodeID int64
		if err := rows.Scan(&accountID, &nodeID); err != nil {
			return nil, fmt.Errorf("scan plus mihomo account route: %w", err)
		}
		routes[accountID] = nodeID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate plus mihomo account routes: %w", err)
	}
	r.routeMu.Lock()
	r.routes = routes
	r.loaded = time.Now()
	r.routeMu.Unlock()
	return routes, nil
}

// InvalidateRoutes is called after a plus route mutation. The short cache is
// useful for normal gateway traffic, but a control-plane mutation must become
// visible immediately rather than waiting for the TTL.
func (r *RoutingAccountRepository) InvalidateRoutes() {
	if r == nil {
		return
	}
	r.routeMu.Lock()
	r.loaded = time.Time{}
	r.routes = make(map[int64]int64)
	r.routeMu.Unlock()
}

// LoadRoutesForWrite exposes the cached route map to the thin repository
// adapter without exporting the storage implementation itself.
func (r *RoutingAccountRepository) LoadRoutesForWrite(ctx context.Context) (map[int64]int64, error) {
	return r.loadRoutes(ctx)
}

// ApplyValuesForWrite applies the same route overlay to a bounded repository
// result such as the OAuth refresh candidate page.
func (r *RoutingAccountRepository) ApplyValuesForWrite(ctx context.Context, accounts []service.Account) ([]service.Account, error) {
	return r.applyValues(ctx, accounts)
}

func proxyFromURL(raw string, previous *service.Proxy) (*service.Proxy, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid proxy URL")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid proxy port")
	}
	proxy := &service.Proxy{}
	if previous != nil {
		*proxy = *previous
	}
	proxy.Protocol = strings.ToLower(parsed.Scheme)
	proxy.Host = parsed.Hostname()
	proxy.Port = port
	proxy.Username, proxy.Password = "", ""
	if parsed.User != nil {
		proxy.Username = parsed.User.Username()
		proxy.Password, _ = parsed.User.Password()
	}
	if proxy.Name == "" {
		proxy.Name = "plus-mihomo-route"
	}
	proxy.Status = service.StatusActive
	proxy.UpdatedAt = time.Now().UTC()
	return proxy, nil
}
