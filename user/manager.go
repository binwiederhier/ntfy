// Package user deals with authentication and authorization against topics
package user

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"heckel.io/ntfy/v2/db"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/payments"
	"heckel.io/ntfy/v2/util"
)

const (
	tierIDPrefix                    = "ti_"
	tierIDLength                    = 8
	syncTopicPrefix                 = "st_"
	syncTopicLength                 = 16
	userIDPrefix                    = "u_"
	userIDLength                    = 12
	userAuthIntentionalSlowDownHash = "$2a$10$YFCQvqQDwIIwnJM1xkAYOeih0dg17UVGanaTStnrSzC8NCWxcLDwy" // Cost should match DefaultUserPasswordBcryptCost
	userHardDeleteAfterDuration     = 7 * 24 * time.Hour
	tokenPrefix                     = "tk_"
	tokenLength                     = 32
	tokenMaxCount                   = 60 // Only keep this many tokens in the table per user
	tag                             = "user_manager"
	schemaStore                     = "user" // Store name in the schema_version table (see db/schema)
)

// Default constants that may be overridden by configs
const (
	DefaultUserStatsQueueWriterInterval = 33 * time.Second // How often the token access stats are written; the daily counts are the limit service's (see package limit)
	DefaultUserPasswordBcryptCost       = 10
	DefaultAccessCacheEnabled           = false
	DefaultAccessCacheReloadInterval    = 67 * time.Second
	DefaultExpiredMagicLinkReapInterval = time.Hour // How often expired email-verify/password-reset links are swept
)

var (
	errNoTokenProvided    = errors.New("no token provided")
	errTopicOwnedByOthers = errors.New("topic owned by others")
	errNoRows             = errors.New("no rows found")
)

// Manager handles user authentication, authorization, and management
type Manager struct {
	config      *Config
	db          *db.DB
	queries     queries
	tokenQueue  map[string]*TokenUpdate // "Queue" to asynchronously write token access stats to the database (Token ID -> TokenUpdate)
	accessCache *accessCache            // In-memory snapshot of user_access; reloaded by accessWritten after every ACL mutation
	quit        chan struct{}           // Closed by Close() to signal background goroutines to stop
	mu          sync.Mutex
}

var _ Auther = (*Manager)(nil)

func newManager(d *db.DB, queries queries, config *Config) (*Manager, error) {
	if config.BcryptCost <= 0 {
		config.BcryptCost = DefaultUserPasswordBcryptCost
	}
	if config.QueueWriterInterval.Seconds() <= 0 {
		config.QueueWriterInterval = DefaultUserStatsQueueWriterInterval
	}
	if config.AccessCacheReloadInterval <= 0 {
		config.AccessCacheReloadInterval = DefaultAccessCacheReloadInterval
	}
	if config.ExpiredMagicLinkReapInterval <= 0 {
		config.ExpiredMagicLinkReapInterval = DefaultExpiredMagicLinkReapInterval
	}
	manager := &Manager{
		config:     config,
		db:         d,
		tokenQueue: make(map[string]*TokenUpdate),
		quit:       make(chan struct{}),
		queries:    queries,
	}
	if err := manager.maybeProvisionUsersAccessAndTokens(); err != nil {
		return nil, err
	}
	if config.AccessCacheEnabled {
		manager.accessCache = newAccessCache(d, queries.selectAccessCacheAll, config.AccessCacheChangedFunc)
		if err := manager.accessCache.Start(config.AccessCacheReloadInterval); err != nil {
			return nil, err
		}
	}
	go manager.asyncQueueWriteLoop(manager.config.QueueWriterInterval)
	go manager.asyncExpiredMagicLinkReapLoop(manager.config.ExpiredMagicLinkReapInterval)
	return manager, nil
}

// RequestAccessCacheReload asks for a reload of the whole access cache soon, e.g. because another
// cluster node changed access entries, and returns at once; bursts are coalesced (see
// accessCache.RequestReload). No-op when the cache is disabled.
func (a *Manager) RequestAccessCacheReload() {
	if a.accessCache == nil {
		return
	}
	a.accessCache.RequestReload()
}

// accessWritten is called after this process wrote access entries (or users): it tells
// Config.AccessWrittenFunc first, so that the other cluster nodes start reloading their access
// cache right away, then reloads this node's cache, so the change applies here before the write
// returns. Never called for a reload alone, which would loop. No reload runs under a.mu, so
// Config.AccessCacheChangedFunc may call back into the manager.
func (a *Manager) accessWritten() error {
	if a.config.AccessWrittenFunc != nil {
		a.config.AccessWrittenFunc()
	}
	if a.accessCache == nil {
		return nil
	}
	return a.accessCache.Reload()
}

// asyncExpiredMagicLinkReapLoop periodically deletes expired email-verification and
// password-reset links so the user_magic_link table does not accumulate dead rows. Expiry is
// already enforced on read, so this is housekeeping only; it replaces the old in-memory
// expireLoop that lived in mail.Sender.
func (a *Manager) asyncExpiredMagicLinkReapLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-a.quit:
			return
		case <-ticker.C:
			if err := a.deleteExpiredMagicLinks(); err != nil {
				log.Tag(tag).Err(err).Warn("Reaping expired magic links failed")
			}
		}
	}
}

// Authenticate checks a login identifier (a username or a verified primary email) and password, and
// returns a User if correct and not marked as deleted. The identifier is resolved in a single query
// via userByNameOrEmail, so a user can log in with either their username or their primary
// email. The method returns in constant-ish time (one query, one bcrypt compare), regardless of
// whether the identifier exists or the password is correct or incorrect.
func (a *Manager) Authenticate(identifier, password string) (*User, error) {
	if identifier == Everyone {
		return nil, ErrUnauthenticated
	}
	user, err := a.userByNameOrEmail(identifier)
	if err != nil {
		log.Tag(tag).Field("user_name", identifier).Err(err).Trace("Authentication of user failed (1)")
		bcrypt.CompareHashAndPassword([]byte(userAuthIntentionalSlowDownHash), []byte("intentional slow-down to avoid timing attacks"))
		return nil, ErrUnauthenticated
	} else if user.Deleted {
		log.Tag(tag).Field("user_name", identifier).Trace("Authentication of user failed (2): user marked deleted")
		bcrypt.CompareHashAndPassword([]byte(userAuthIntentionalSlowDownHash), []byte("intentional slow-down to avoid timing attacks"))
		return nil, ErrUnauthenticated
	} else if err := bcrypt.CompareHashAndPassword([]byte(user.Hash), []byte(password)); err != nil {
		log.Tag(tag).Field("user_name", identifier).Err(err).Trace("Authentication of user failed (3)")
		return nil, ErrUnauthenticated
	}
	return user, nil
}

// AuthenticateToken checks if the token exists and returns the associated User if it does.
// The method sets the User.Token value to the token that was used for authentication.
func (a *Manager) AuthenticateToken(token string) (*User, error) {
	if len(token) != tokenLength {
		return nil, ErrUnauthenticated
	}
	user, err := a.userByToken(token)
	if err != nil {
		log.Tag(tag).Field("token", token).Err(err).Trace("Authentication of token failed")
		return nil, ErrUnauthenticated
	}
	user.Token = token
	return user, nil
}

// AddUser adds a user with the given username, password and role
func (a *Manager) AddUser(username, password string, role Role, hashed, termsAccepted bool) error {
	hash, err := a.maybeHashPassword(password, hashed)
	if err != nil {
		return err
	}
	var accepted time.Time
	if termsAccepted {
		accepted = time.Now()
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.addUserTx(tx, username, hash, role, false, accepted)
	})
}

// addUserTx adds a user with the given username, password hash and role to the database. A zero
// termsAccepted stores no acceptance.
func (a *Manager) addUserTx(tx *sql.Tx, username, hash string, role Role, provisioned bool, termsAccepted time.Time) error {
	if !AllowedUsername(username) || !AllowedRole(role) {
		return ErrInvalidArgument
	}
	userID := util.RandomStringPrefix(userIDPrefix, userIDLength)
	syncTopic := util.RandomStringPrefix(syncTopicPrefix, syncTopicLength)
	now := time.Now().Unix()
	var accepted sql.NullInt64
	if !termsAccepted.IsZero() {
		accepted = sql.NullInt64{Int64: termsAccepted.Unix(), Valid: true}
	}
	if _, err := tx.Exec(a.queries.insertUser, userID, username, hash, string(role), syncTopic, provisioned, accepted, now); err != nil {
		if db.IsUniqueConstraintError(err) {
			return ErrUserExists
		}
		return err
	}
	return nil
}

// RemoveUser deletes the user with the given username. The function returns nil on success, even
// if the user did not exist in the first place.
func (a *Manager) RemoveUser(username string) error {
	if err := a.CanChangeUser(username); err != nil {
		return err
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.removeUserTx(tx, username)
	})
	if err != nil {
		return err
	}
	// Reload user-specific parts of the access cache
	return a.accessWritten()
}

// removeUserTx deletes the user with the given username
func (a *Manager) removeUserTx(tx *sql.Tx, username string) error {
	if !AllowedUsername(username) {
		return ErrInvalidArgument
	}
	// Rows in user_access, user_token, etc. are deleted via foreign keys
	if _, err := tx.Exec(a.queries.deleteUser, username); err != nil {
		return err
	}
	return nil
}

// MarkUserRemoved sets the deleted flag on the user, and deletes all access tokens. This prevents
// successful auth via Authenticate. A background process will delete the user at a later date.
func (a *Manager) MarkUserRemoved(user *User) error {
	if !AllowedUsername(user.Name) {
		return ErrInvalidArgument
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		if err := a.resetUserAccessTx(tx, user.Name); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.deleteAllToken, user.ID); err != nil {
			return err
		}
		deletedTime := time.Now().Add(userHardDeleteAfterDuration).Unix()
		if _, err := tx.Exec(a.queries.updateUserDeleted, deletedTime, user.ID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Reload user-specific parts of the access cache
	return a.accessWritten()
}

// RemoveDeletedUsers deletes all users that have been marked deleted
func (a *Manager) RemoveDeletedUsers() error {
	res, err := a.db.Exec(a.queries.deleteUsersMarked, time.Now().Unix())
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	} else if affected == 0 {
		return nil
	}
	// Full cache reload, because we don't know which users were affected.
	return a.accessWritten()
}

// ChangePassword changes a user's password
func (a *Manager) ChangePassword(username, password string, hashed bool) error {
	if err := a.CanChangeUser(username); err != nil {
		return err
	}
	hash, err := a.maybeHashPassword(password, hashed)
	if err != nil {
		return err
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.changePasswordHashTx(tx, username, hash)
	})
}

// changePasswordHashTx changes a user's password hash, and drops any outstanding password-reset
// link: a link mailed before the new password was chosen must not outrank it (GHSA-m9m8-2vc6-xgv4).
// Every password write goes through here, so no caller can forget. Email-verify links are a
// different kind and survive, so a password change does not strand a pending address.
func (a *Manager) changePasswordHashTx(tx *sql.Tx, username, hash string) error {
	if _, err := tx.Exec(a.queries.updateUserPass, hash, username); err != nil {
		return err
	}
	if _, err := tx.Exec(a.queries.deleteMagicLinkResetByUsername, string(MagicLinkKindPasswordReset), username); err != nil {
		return err
	}
	return nil
}

// ChangeRole changes a user's role. When a role is changed from RoleUser to RoleAdmin,
// all existing access control entries (Grant) are removed, since they are no longer needed.
func (a *Manager) ChangeRole(username string, role Role) error {
	if err := a.CanChangeUser(username); err != nil {
		return err
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.changeRoleTx(tx, username, role)
	})
	if err != nil {
		return err
	}
	// Full cache reload: Role changes are extremely rare.
	return a.accessWritten()
}

// changeRoleTx changes a user's role
func (a *Manager) changeRoleTx(tx *sql.Tx, username string, role Role) error {
	if !AllowedUsername(username) || !AllowedRole(role) {
		return ErrInvalidArgument
	}
	if _, err := tx.Exec(a.queries.updateUserRole, string(role), username); err != nil {
		return err
	}
	// If changing to admin, remove all access entries
	if role == RoleAdmin {
		if err := a.resetUserAccessTx(tx, username); err != nil {
			return err
		}
	}
	return nil
}

// CanChangeUser checks if the user with the given username can be changed.
// This is used to prevent changes to provisioned users, which are defined in the config file.
func (a *Manager) CanChangeUser(username string) error {
	user, err := a.User(username)
	if err != nil {
		return err
	} else if user.Provisioned {
		return ErrProvisionedUserChange
	}
	return nil
}

// changeProvisionedTx changes the provisioned status of a user
func (a *Manager) changeProvisionedTx(tx *sql.Tx, username string, provisioned bool) error {
	if _, err := tx.Exec(a.queries.updateUserProvisioned, provisioned, username); err != nil {
		return err
	}
	return nil
}

// ChangeSettings persists the user settings
func (a *Manager) ChangeSettings(userID string, prefs *Prefs) error {
	b, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	if _, err := a.db.Exec(a.queries.updateUserPrefs, string(b), userID); err != nil {
		return err
	}
	return nil
}

// ChangeTier changes a user's tier using the tier code. This function does not delete reservations, messages,
// or attachments, even if the new tier has lower limits in this regard. That has to be done elsewhere.
func (a *Manager) ChangeTier(username, tier string) error {
	if !AllowedUsername(username) {
		return ErrInvalidArgument
	}
	t, err := a.Tier(tier)
	if err != nil {
		return err
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		if err := a.checkReservationsLimitTx(tx, username, t.ReservationLimit); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.updateUserTier, tier, username); err != nil {
			return err
		}
		return nil
	})
}

// ResetTier removes the tier from the given user
func (a *Manager) ResetTier(username string) error {
	if !AllowedUsername(username) && username != Everyone && username != "" {
		return ErrInvalidArgument
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		if err := a.checkReservationsLimitTx(tx, username, 0); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.deleteUserTier, username); err != nil {
			return err
		}
		return nil
	})
}

func (a *Manager) checkReservationsLimitTx(tx *sql.Tx, username string, reservationsLimit int64) error {
	u, err := a.userTx(tx, username)
	if err != nil {
		return err
	}
	if u.Tier != nil && reservationsLimit < u.Tier.ReservationLimit {
		reservations, err := a.reservationsTx(tx, username)
		if err != nil {
			return err
		} else if int64(len(reservations)) > reservationsLimit {
			return ErrTooManyReservations
		}
	}
	return nil
}

func (a *Manager) asyncQueueWriteLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-a.quit:
			return
		case <-ticker.C:
			if err := a.writeTokenUpdateQueue(); err != nil {
				log.Tag(tag).Err(err).Warn("Writing token update queue failed")
			}
		}
	}
}

// User returns the user with the given username if it exists, or ErrUserNotFound otherwise
func (a *Manager) User(username string) (*User, error) {
	return a.userTx(a.db, username)
}

func (a *Manager) userTx(tx db.Querier, username string) (*User, error) {
	rows, err := tx.Query(a.queries.selectUserByName, username)
	if err != nil {
		return nil, err
	}
	return a.readUser(rows)
}

// UserByID returns the user with the given ID if it exists, or ErrUserNotFound otherwise
func (a *Manager) UserByID(id string) (*User, error) {
	rows, err := a.db.Query(a.queries.selectUserByID, id)
	if err != nil {
		return nil, err
	}
	return a.readUser(rows)
}

// UserByEmailOrUsername resolves an identifier to a single user, trying it first as a primary
// email address and then as a username. A verified, owned email takes precedence over a
// freely-chosen username, so a look-alike username cannot shadow the email's real owner. Returns
// ErrUserNotFound if neither matches.
func (a *Manager) UserByEmailOrUsername(identifier string) (*User, error) {
	if userID, err := a.UserIDByPrimaryEmail(identifier); err == nil {
		if u, err := a.UserByID(userID); err == nil {
			return u, nil
		}
	}
	return a.User(identifier)
}

// userByNameOrEmail resolves a login identifier to a single user in one query, matching it
// against the username first and a verified primary email address second. This is the INVERSE
// precedence of UserByEmailOrUsername (used by password reset): at login a freely-chosen username
// must win over a look-alike primary email, so a user whose username happens to equal another
// account's email is not locked out of their own account. Because Authenticate still gates the match
// on a password check, returning the username owner here never grants access to the email owner's
// account. Returns ErrUserNotFound if neither matches.
func (a *Manager) userByNameOrEmail(identifier string) (*User, error) {
	rows, err := a.db.Query(a.queries.selectUserByNameOrPrimaryEmail, identifier, identifier, identifier)
	if err != nil {
		return nil, err
	}
	return a.readUser(rows)
}

// userByToken returns the user with the given token if it exists and is not expired, or ErrUserNotFound otherwise
func (a *Manager) userByToken(token string) (*User, error) {
	rows, err := a.db.Query(a.queries.selectUserByToken, token, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	return a.readUser(rows)
}

// UserByStripeCustomer returns the user with the given Stripe customer ID if it exists, or ErrUserNotFound otherwise
func (a *Manager) UserByStripeCustomer(customerID string) (*User, error) {
	rows, err := a.db.Query(a.queries.selectUserByStripeCustomerID, customerID)
	if err != nil {
		return nil, err
	}
	return a.readUser(rows)
}

// UsersByIDs returns the users with the given IDs in a single query, keyed by user ID. Unknown IDs
// are left out. Like UserByID, it reads from the primary, so a just-deleted or demoted user is seen.
func (a *Manager) UsersByIDs(ids []string) (map[string]*User, error) {
	usersByID := make(map[string]*User)
	if len(ids) == 0 {
		return usersByID, nil
	}
	idsJSON, err := json.Marshal(ids) // One fixed query for any number of IDs, see the query
	if err != nil {
		return nil, err
	}
	rows, err := a.db.Query(a.queries.selectUsersByIDs, string(idsJSON))
	if err != nil {
		return nil, err
	}
	users, err := a.readUsers(rows)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		usersByID[u.ID] = u
	}
	return usersByID, nil
}

// Users returns a list of users. It loads all users in a single query
// rather than one query per user to avoid N+1 performance issues.
func (a *Manager) Users() ([]*User, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectUsers)
	if err != nil {
		return nil, err
	}
	return a.readUsers(rows)
}

// UsersCount returns the number of users in the database
func (a *Manager) UsersCount() (int64, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectUserCount)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, errNoRows
	}
	var count int64
	if err := rows.Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func (a *Manager) readUser(rows *sql.Rows) (*User, error) {
	defer rows.Close()
	if !rows.Next() {
		return nil, ErrUserNotFound
	}
	user, err := a.scanUser(rows)
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (a *Manager) readUsers(rows *sql.Rows) ([]*User, error) {
	defer rows.Close()
	users := make([]*User, 0)
	for rows.Next() {
		user, err := a.scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (a *Manager) scanUser(rows *sql.Rows) (*User, error) {
	var id, username, hash, role, prefs, syncTopic string
	var provisioned bool
	var stripeCustomerID, stripeSubscriptionID, stripeSubscriptionStatus, stripeSubscriptionInterval, stripeMonthlyPriceID, stripeYearlyPriceID, tierID, tierCode, tierName sql.NullString
	var messagesLimit, messagesExpiryDuration, emailsLimit, callsLimit, reservationsLimit, attachmentFileSizeLimit, attachmentTotalSizeLimit, attachmentExpiryDuration, attachmentBandwidthLimit, stripeSubscriptionPaidUntil, stripeSubscriptionCancelAt, deleted, termsAccepted sql.NullInt64
	if err := rows.Scan(&id, &username, &hash, &role, &prefs, &syncTopic, &provisioned, &termsAccepted, &stripeCustomerID, &stripeSubscriptionID, &stripeSubscriptionStatus, &stripeSubscriptionInterval, &stripeSubscriptionPaidUntil, &stripeSubscriptionCancelAt, &deleted, &tierID, &tierCode, &tierName, &messagesLimit, &messagesExpiryDuration, &emailsLimit, &callsLimit, &reservationsLimit, &attachmentFileSizeLimit, &attachmentTotalSizeLimit, &attachmentExpiryDuration, &attachmentBandwidthLimit, &stripeMonthlyPriceID, &stripeYearlyPriceID); err != nil {
		return nil, err
	} else if err := rows.Err(); err != nil {
		return nil, err
	}
	user := &User{
		ID:          id,
		Name:        username,
		Hash:        hash,
		Role:        Role(role),
		Prefs:       &Prefs{},
		SyncTopic:   syncTopic,
		Provisioned: provisioned,
		Billing: &Billing{
			StripeCustomerID:            stripeCustomerID.String,                                            // May be empty
			StripeSubscriptionID:        stripeSubscriptionID.String,                                        // May be empty
			StripeSubscriptionStatus:    payments.SubscriptionStatus(stripeSubscriptionStatus.String),       // May be empty
			StripeSubscriptionInterval:  payments.PriceRecurringInterval(stripeSubscriptionInterval.String), // May be empty
			StripeSubscriptionPaidUntil: time.Unix(stripeSubscriptionPaidUntil.Int64, 0),                    // May be zero
			StripeSubscriptionCancelAt:  time.Unix(stripeSubscriptionCancelAt.Int64, 0),                     // May be zero
		},
		Deleted: deleted.Valid,
	}
	if termsAccepted.Valid {
		user.TermsAccepted = time.Unix(termsAccepted.Int64, 0)
	}
	if err := json.Unmarshal([]byte(prefs), user.Prefs); err != nil {
		return nil, err
	}
	if tierCode.Valid {
		// See readTier() when this is changed!
		user.Tier = &Tier{
			ID:                       tierID.String,
			Code:                     tierCode.String,
			Name:                     tierName.String,
			MessageLimit:             messagesLimit.Int64,
			MessageExpiryDuration:    time.Duration(messagesExpiryDuration.Int64) * time.Second,
			EmailLimit:               emailsLimit.Int64,
			CallLimit:                callsLimit.Int64,
			ReservationLimit:         reservationsLimit.Int64,
			AttachmentFileSizeLimit:  attachmentFileSizeLimit.Int64,
			AttachmentTotalSizeLimit: attachmentTotalSizeLimit.Int64,
			AttachmentExpiryDuration: time.Duration(attachmentExpiryDuration.Int64) * time.Second,
			AttachmentBandwidthLimit: attachmentBandwidthLimit.Int64,
			StripeMonthlyPriceID:     stripeMonthlyPriceID.String, // May be empty
			StripeYearlyPriceID:      stripeYearlyPriceID.String,  // May be empty
		}
	}
	return user, nil
}

func (a *Manager) maybeHashPassword(password string, hashed bool) (string, error) {
	if hashed {
		if err := ValidPasswordHash(password, a.config.BcryptCost); err != nil {
			return "", err
		}
		return password, nil
	}
	return HashPassword(password, a.config.BcryptCost)
}

// Authorize returns nil if the given user has access to the given topic using the desired
// permission. The user param may be nil to signal an anonymous user.
func (a *Manager) Authorize(user *User, topic string, perm Permission) error {
	if user != nil && user.Role == RoleAdmin {
		return nil // Admin can do everything
	}
	// A user always has full access to their own sync topic, which the apps use
	// to sync subscriptions/settings across devices. Without this, an
	// auth-default-access of "deny-all" locks the user out of their own sync
	// topic (no ACL entry is created for it at user creation). See #733.
	if user != nil && user.SyncTopic != "" && subtle.ConstantTimeCompare([]byte(topic), []byte(user.SyncTopic)) == 1 {
		return nil
	}
	username := Everyone
	if user != nil {
		username = user.Name
	}
	// Select the read/write permissions for this user/topic combo.
	read, write, found, err := a.authorizeTopicAccess(username, topic)
	if err != nil {
		return err
	} else if !found {
		return a.resolvePerms(a.config.DefaultAccess, perm)
	}
	return a.resolvePerms(NewPermission(read, write), perm)
}

func (a *Manager) resolvePerms(base, perm Permission) error {
	if perm == PermissionRead && base.IsRead() {
		return nil
	} else if perm == PermissionWrite && base.IsWrite() {
		return nil
	}
	return ErrUnauthorized
}

// AllowAccess adds or updates an entry in the access control list for a specific user. It controls
// read/write access to a topic. The parameter topicPattern may include wildcards (*). The ACL entry
// owner may either be a user (username), or the system (empty).
func (a *Manager) AllowAccess(username string, topicPattern string, permission Permission) error {
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.allowAccessTx(tx, username, topicPattern, permission, false)
	})
	if err != nil {
		return err
	}
	// Only this user's row set changed; refresh their slice only.
	return a.accessWritten()
}

func (a *Manager) allowAccessTx(tx *sql.Tx, username string, topicPattern string, permission Permission, provisioned bool) error {
	if !AllowedUsername(username) && username != Everyone {
		return ErrInvalidArgument
	} else if !AllowedTopicPattern(topicPattern) {
		return ErrInvalidArgument
	}
	_, err := tx.Exec(a.queries.upsertUserAccess, username, toSQLWildcard(topicPattern), permission.IsRead(), permission.IsWrite(), "", "", provisioned)
	return err
}

// ResetAccess removes an access control list entry for a specific username/topic, or (if topic is
// empty) for an entire user. The parameter topicPattern may include wildcards (*).
func (a *Manager) ResetAccess(username string, topicPattern string) error {
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.resetAccessTx(tx, username, topicPattern)
	})
	if err != nil {
		return err
	}
	return a.accessWritten()
}

func (a *Manager) resetAccessTx(tx *sql.Tx, username string, topicPattern string) error {
	if !AllowedUsername(username) && username != Everyone && username != "" {
		return ErrInvalidArgument
	} else if !AllowedTopicPattern(topicPattern) && topicPattern != "" {
		return ErrInvalidArgument
	}
	if username == "" && topicPattern == "" {
		_, err := tx.Exec(a.queries.deleteAllAccess)
		return err
	} else if topicPattern == "" {
		return a.resetUserAccessTx(tx, username)
	}
	return a.resetTopicAccessTx(tx, username, topicPattern)
}

// DefaultAccess returns the default read/write access if no access control entry matches
func (a *Manager) DefaultAccess() Permission {
	return a.config.DefaultAccess
}

// AllowReservation tests if a user may create an access control entry for the given topic.
// If there are any ACL entries that are not owned by the user, an error is returned.
func (a *Manager) AllowReservation(username string, topic string) error {
	if (!AllowedUsername(username) && username != Everyone) || !AllowedTopic(topic) {
		return ErrInvalidArgument
	}
	otherCount, err := a.otherAccessCount(username, topic)
	if err != nil {
		return err
	}
	if otherCount > 0 {
		return errTopicOwnedByOthers
	}
	return nil
}

// authorizeTopicAccess returns the read/write permissions for the given username and topic.
// The found return value indicates whether an ACL entry was found at all.
//
// Priority:
//   - Specific user beats Everyone
//   - Longer pattern beats shorter (a more specific rule beats a more general one,
//     e.g. "test*" > "*")
//   - Write beats read at equal length
//
// When AccessCacheEnabled is true (config), the lookup is served entirely from
// the in-memory snapshot maintained by accessCache. Otherwise the original SQL
// query is executed against the database on every call.
func (a *Manager) authorizeTopicAccess(usernameOrEveryone, topic string) (read, write, found bool, err error) {
	if a.accessCache != nil {
		read, write, found = a.accessCache.Lookup(usernameOrEveryone, topic)
		return read, write, found, nil
	}
	rows, err := a.db.ReadOnly().Query(a.queries.selectTopicPerms, Everyone, usernameOrEveryone, topic)
	if err != nil {
		return false, false, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, false, false, nil
	}
	if err := rows.Scan(&read, &write); err != nil {
		return false, false, false, err
	} else if err := rows.Err(); err != nil {
		return false, false, false, err
	}
	return read, write, true, nil
}

// AllGrants returns all user-specific access control entries, mapped to their respective user IDs
func (a *Manager) AllGrants() (map[string][]Grant, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectUserAllAccess)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := make(map[string][]Grant, 0)
	for rows.Next() {
		var userID, topic string
		var read, write, provisioned bool
		if err := rows.Scan(&userID, &topic, &read, &write, &provisioned); err != nil {
			return nil, err
		} else if err := rows.Err(); err != nil {
			return nil, err
		}
		if _, ok := grants[userID]; !ok {
			grants[userID] = make([]Grant, 0)
		}
		grants[userID] = append(grants[userID], Grant{
			TopicPattern: fromSQLWildcard(topic),
			Permission:   NewPermission(read, write),
			Provisioned:  provisioned,
		})
	}
	return grants, nil
}

// Grants returns all user-specific access control entries
func (a *Manager) Grants(username string) ([]Grant, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectUserAccess, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := make([]Grant, 0)
	for rows.Next() {
		var topic string
		var read, write, provisioned bool
		if err := rows.Scan(&topic, &read, &write, &provisioned); err != nil {
			return nil, err
		} else if err := rows.Err(); err != nil {
			return nil, err
		}
		grants = append(grants, Grant{
			TopicPattern: fromSQLWildcard(topic),
			Permission:   NewPermission(read, write),
			Provisioned:  provisioned,
		})
	}
	return grants, nil
}

// AddReservation creates two access control entries for the given topic: one with full read/write
// access for the given user, and one for Everyone with the given permission. Both entries are
// created atomically in a single transaction. If limit is > 0, the reservation count is checked
// inside the transaction and ErrTooManyReservations is returned if the limit would be exceeded.
func (a *Manager) AddReservation(username string, topic string, everyone Permission, limit int64) error {
	if !AllowedUsername(username) || username == Everyone || !AllowedTopic(topic) {
		return ErrInvalidArgument
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		if limit > 0 {
			hasReservation, err := a.hasReservationTx(tx, username, topic)
			if err != nil {
				return err
			}
			if !hasReservation {
				count, err := a.reservationsCountTx(tx, username)
				if err != nil {
					return err
				}
				if count >= limit {
					return ErrTooManyReservations
				}
			}
		}
		if _, err := tx.Exec(a.queries.upsertUserAccess, username, toSQLWildcard(topic), true, true, username, username, false); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.upsertUserAccess, Everyone, toSQLWildcard(topic), everyone.IsRead(), everyone.IsWrite(), username, username, false); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Both user's and Everyone's rows changed.
	return a.accessWritten()
}

// RemoveReservations deletes the access control entries associated with the given username/topic,
// as well as all entries with Everyone/topic. All deletions are performed atomically in a single
// transaction.
func (a *Manager) RemoveReservations(username string, topics ...string) error {
	if !AllowedUsername(username) || username == Everyone || len(topics) == 0 {
		return ErrInvalidArgument
	}
	for _, topic := range topics {
		if !AllowedTopic(topic) {
			return ErrInvalidArgument
		}
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		for _, topic := range topics {
			if err := a.removeReservationAccessTx(tx, username, topic); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Mirror the DB: rows for this user and any Everyone rows owned by this
	// user are gone. Refresh both slices.
	return a.accessWritten()
}

// Reservations returns all user-owned topics, and the associated everyone-access
func (a *Manager) Reservations(username string) ([]Reservation, error) {
	// Read from the primary, not a replica: this backs GET /account, which the web app refetches
	// immediately after a sync event. Replication lag would otherwise show stale data.
	return a.reservationsTx(a.db, username)
}

func (a *Manager) reservationsTx(tx db.Querier, username string) ([]Reservation, error) {
	rows, err := tx.Query(a.queries.selectUserReservations, Everyone, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reservations := make([]Reservation, 0)
	for rows.Next() {
		var topic string
		var ownerRead, ownerWrite bool
		var everyoneRead, everyoneWrite sql.NullBool
		if err := rows.Scan(&topic, &ownerRead, &ownerWrite, &everyoneRead, &everyoneWrite); err != nil {
			return nil, err
		} else if err := rows.Err(); err != nil {
			return nil, err
		}
		reservations = append(reservations, Reservation{
			Topic:    fromSQLWildcard(topic),
			Owner:    NewPermission(ownerRead, ownerWrite),
			Everyone: NewPermission(everyoneRead.Bool, everyoneWrite.Bool),
		})
	}
	return reservations, nil
}

// HasReservation returns true if the given topic access is owned by the user
func (a *Manager) HasReservation(username, topic string) (bool, error) {
	return a.hasReservationTx(a.db, username, topic)
}

func (a *Manager) hasReservationTx(tx db.Querier, username, topic string) (bool, error) {
	rows, err := tx.Query(a.queries.selectUserHasReservation, username, escapeUnderscore(topic))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, errNoRows
	}
	var count int64
	if err := rows.Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// ReservationsCount returns the number of reservations owned by this user
func (a *Manager) ReservationsCount(username string) (int64, error) {
	return a.reservationsCountTx(a.db, username)
}

func (a *Manager) reservationsCountTx(tx db.Querier, username string) (int64, error) {
	rows, err := tx.Query(a.queries.selectUserReservationsCount, username)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, errNoRows
	}
	var count int64
	if err := rows.Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// ReservationOwner returns user ID of the user that owns this topic, or an empty string if it's not owned by anyone
func (a *Manager) ReservationOwner(topic string) (string, error) {
	rows, err := a.db.Query(a.queries.selectUserReservationsOwner, escapeUnderscore(topic))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", nil
	}
	var ownerUserID string
	if err := rows.Scan(&ownerUserID); err != nil {
		return "", err
	}
	return ownerUserID, nil
}

// RemoveExcessReservations removes reservations that exceed the given limit for the user.
// It returns the list of topics whose reservations were removed. The read and removal are
// performed atomically in a single transaction to avoid issues with stale replica data.
func (a *Manager) RemoveExcessReservations(username string, limit int64) ([]string, error) {
	removedTopics, err := db.QueryTx(a.db, func(tx *sql.Tx) ([]string, error) {
		reservations, err := a.reservationsTx(tx, username)
		if err != nil {
			return nil, err
		}
		if int64(len(reservations)) <= limit {
			return []string{}, nil
		}
		removedTopics := make([]string, 0)
		for i := int64(len(reservations)) - 1; i >= limit; i-- {
			topic := reservations[i].Topic
			if err := a.removeReservationAccessTx(tx, username, topic); err != nil {
				return nil, err
			}
			removedTopics = append(removedTopics, topic)
		}
		return removedTopics, nil
	})
	if err != nil {
		return nil, err
	}
	if len(removedTopics) > 0 {
		// removeReservationAccessTx deletes rows owned by this user and the
		// matching Everyone rows, so we refresh the access cache.
		if err := a.accessWritten(); err != nil {
			return nil, err
		}
	}
	return removedTopics, nil
}

// otherAccessCount returns the number of access entries for the given topic that are not owned by the user.
// The exact match compares against the stored (escaped) form; the LIKE value must be the raw topic.
func (a *Manager) otherAccessCount(username, topic string) (int, error) {
	rows, err := a.db.Query(a.queries.selectOtherAccessCount, escapeUnderscore(topic), topic, username)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, errNoRows
	}
	var count int
	if err := rows.Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func (a *Manager) removeReservationAccessTx(tx *sql.Tx, username, topic string) error {
	if err := a.resetTopicAccessTx(tx, username, topic); err != nil {
		return err
	}
	return a.resetTopicAccessTx(tx, Everyone, topic)
}

func (a *Manager) resetUserAccessTx(tx *sql.Tx, username string) error {
	if !AllowedUsername(username) && username != Everyone {
		return ErrInvalidArgument
	}
	_, err := tx.Exec(a.queries.deleteUserAccess, username, username)
	return err
}

func (a *Manager) resetTopicAccessTx(tx *sql.Tx, username, topicPattern string) error {
	if !AllowedUsername(username) && username != Everyone && username != "" {
		return ErrInvalidArgument
	} else if !AllowedTopicPattern(topicPattern) && topicPattern != "" {
		return ErrInvalidArgument
	}
	_, err := tx.Exec(a.queries.deleteTopicAccess, username, username, toSQLWildcard(topicPattern))
	return err
}

// CreateToken generates a random token for the given user and returns it. The token expires
// after a fixed duration unless ChangeToken is called. This function also prunes tokens for the
// given user, if there are too many of them.
func (a *Manager) CreateToken(userID, label string, expires time.Time, origin netip.Addr, provisioned bool) (*Token, error) {
	return db.QueryTx(a.db, func(tx *sql.Tx) (*Token, error) {
		return a.createTokenTx(tx, userID, GenerateToken(), label, time.Now(), origin, expires, tokenMaxCount, provisioned)
	})
}

// createTokenTx creates a new token and prunes excess tokens if the count exceeds maxTokenCount.
// If maxTokenCount is 0, no pruning is performed.
func (a *Manager) createTokenTx(tx *sql.Tx, userID, token, label string, lastAccess time.Time, lastOrigin netip.Addr, expires time.Time, maxTokenCount int, provisioned bool) (*Token, error) {
	if _, err := tx.Exec(a.queries.upsertToken, userID, token, label, lastAccess.Unix(), lastOrigin.String(), expires.Unix(), provisioned); err != nil {
		return nil, err
	}
	if maxTokenCount > 0 {
		var tokenCount int
		if err := tx.QueryRow(a.queries.selectTokenCount, userID).Scan(&tokenCount); err != nil {
			return nil, err
		}
		if tokenCount > maxTokenCount {
			// This pruning logic is done in two queries for efficiency. The SELECT above is a lookup
			// on two indices, whereas the query below is a full table scan.
			if _, err := tx.Exec(a.queries.deleteExcessTokens, userID, userID, maxTokenCount); err != nil {
				return nil, err
			}
		}
	}
	return &Token{
		Value:       token,
		Label:       label,
		LastAccess:  lastAccess,
		LastOrigin:  lastOrigin,
		Expires:     expires,
		Provisioned: provisioned,
	}, nil
}

// ChangeToken updates a token's label and/or expiry date
func (a *Manager) ChangeToken(userID, token string, label *string, expires *time.Time) (*Token, error) {
	if token == "" {
		return nil, errNoTokenProvided
	}
	if err := a.canChangeToken(userID, token); err != nil {
		return nil, err
	}
	t, err := a.Token(userID, token)
	if err != nil {
		return nil, err
	}
	if label != nil {
		t.Label = *label
	}
	if expires != nil {
		t.Expires = *expires
	}
	if _, err := a.db.Exec(a.queries.updateToken, t.Label, t.Expires.Unix(), userID, token); err != nil {
		return nil, err
	}
	return t, nil
}

// RemoveToken deletes the token defined in User.Token
func (a *Manager) RemoveToken(userID, token string) error {
	if err := a.canChangeToken(userID, token); err != nil {
		return err
	}
	if token == "" {
		return errNoTokenProvided
	}
	if _, err := a.db.Exec(a.queries.deleteToken, userID, token); err != nil {
		return err
	}
	return nil
}

// canChangeToken checks if the token can be changed. If the token is provisioned, it cannot be changed.
func (a *Manager) canChangeToken(userID, token string) error {
	t, err := a.Token(userID, token)
	if err != nil {
		return err
	} else if t.Provisioned {
		return ErrProvisionedTokenChange
	}
	return nil
}

// Token returns a specific token for a user
func (a *Manager) Token(userID, token string) (*Token, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectToken, userID, token)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return a.readToken(rows)
}

// Tokens returns all existing tokens for the user with the given user ID
func (a *Manager) Tokens(userID string) ([]*Token, error) {
	// Primary read: backs GET /account (read-your-writes after a sync event).
	rows, err := a.db.Query(a.queries.selectTokens, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]*Token, 0)
	for {
		token, err := a.readToken(rows)
		if errors.Is(err, ErrTokenNotFound) {
			break
		} else if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, nil
}

func (a *Manager) allProvisionedTokens() ([]*Token, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectAllProvisionedTokens)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]*Token, 0)
	for {
		token, err := a.readToken(rows)
		if errors.Is(err, ErrTokenNotFound) {
			break
		} else if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, nil
}

// RemoveExpiredTokens deletes all expired tokens from the database
func (a *Manager) RemoveExpiredTokens() error {
	if _, err := a.db.Exec(a.queries.deleteExpiredTokens, time.Now().Unix()); err != nil {
		return err
	}
	return nil
}

// EnqueueTokenUpdate adds the token update to a queue which writes out token access times
// in batches at a regular interval
func (a *Manager) EnqueueTokenUpdate(tokenID string, update *TokenUpdate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokenQueue[tokenID] = update
}

func (a *Manager) writeTokenUpdateQueue() error {
	a.mu.Lock()
	if len(a.tokenQueue) == 0 {
		a.mu.Unlock()
		log.Tag(tag).Trace("No token updates to commit")
		return nil
	}
	tokenQueue := a.tokenQueue
	a.tokenQueue = make(map[string]*TokenUpdate)
	a.mu.Unlock()

	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		log.Tag(tag).Debug("Writing token update queue for %d token(s)", len(tokenQueue))
		for tokenID, update := range tokenQueue {
			log.Tag(tag).Trace("Updating token %s with last access time %v", tokenID, update.LastAccess.Unix())
			if err := a.updateTokenLastAccessTx(tx, tokenID, update.LastAccess.Unix(), update.LastOrigin.String()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *Manager) updateTokenLastAccessTx(tx *sql.Tx, token string, lastAccess int64, lastOrigin string) error {
	if _, err := tx.Exec(a.queries.updateTokenLastAccess, lastAccess, lastOrigin, token); err != nil {
		return err
	}
	return nil
}

func (a *Manager) readToken(rows *sql.Rows) (*Token, error) {
	var token, label, lastOrigin string
	var lastAccess, expires int64
	var provisioned bool
	if !rows.Next() {
		return nil, ErrTokenNotFound
	}
	if err := rows.Scan(&token, &label, &lastAccess, &lastOrigin, &expires, &provisioned); err != nil {
		return nil, err
	} else if err := rows.Err(); err != nil {
		return nil, err
	}
	lastOriginIP, err := netip.ParseAddr(lastOrigin)
	if err != nil {
		lastOriginIP = netip.IPv4Unspecified()
	}
	return &Token{
		Value:       token,
		Label:       label,
		LastAccess:  time.Unix(lastAccess, 0),
		LastOrigin:  lastOriginIP,
		Expires:     time.Unix(expires, 0),
		Provisioned: provisioned,
	}, nil
}

// AddTier creates a new tier in the database
func (a *Manager) AddTier(tier *Tier) error {
	if tier.ID == "" {
		tier.ID = util.RandomStringPrefix(tierIDPrefix, tierIDLength)
	}
	if _, err := a.db.Exec(a.queries.insertTier, tier.ID, tier.Code, tier.Name, tier.MessageLimit, int64(tier.MessageExpiryDuration.Seconds()), tier.EmailLimit, tier.CallLimit, tier.ReservationLimit, tier.AttachmentFileSizeLimit, tier.AttachmentTotalSizeLimit, int64(tier.AttachmentExpiryDuration.Seconds()), tier.AttachmentBandwidthLimit, nullString(tier.StripeMonthlyPriceID), nullString(tier.StripeYearlyPriceID)); err != nil {
		return err
	}
	return nil
}

// UpdateTier updates a tier's properties in the database
func (a *Manager) UpdateTier(tier *Tier) error {
	if _, err := a.db.Exec(a.queries.updateTier, tier.Name, tier.MessageLimit, int64(tier.MessageExpiryDuration.Seconds()), tier.EmailLimit, tier.CallLimit, tier.ReservationLimit, tier.AttachmentFileSizeLimit, tier.AttachmentTotalSizeLimit, int64(tier.AttachmentExpiryDuration.Seconds()), tier.AttachmentBandwidthLimit, nullString(tier.StripeMonthlyPriceID), nullString(tier.StripeYearlyPriceID), tier.Code); err != nil {
		return err
	}
	return nil
}

// RemoveTier deletes the tier with the given code
func (a *Manager) RemoveTier(code string) error {
	if !AllowedTier(code) {
		return ErrInvalidArgument
	}
	// This fails if any user has this tier
	if _, err := a.db.Exec(a.queries.deleteTier, code); err != nil {
		return err
	}
	return nil
}

// Tiers returns a list of all Tier structs
func (a *Manager) Tiers() ([]*Tier, error) {
	rows, err := a.db.ReadOnly().Query(a.queries.selectTiers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tiers := make([]*Tier, 0)
	for {
		tier, err := a.readTier(rows)
		if errors.Is(err, ErrTierNotFound) {
			break
		} else if err != nil {
			return nil, err
		}
		tiers = append(tiers, tier)
	}
	return tiers, nil
}

// Tier returns a Tier based on the code, or ErrTierNotFound if it does not exist
func (a *Manager) Tier(code string) (*Tier, error) {
	rows, err := a.db.Query(a.queries.selectTierByCode, code)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return a.readTier(rows)
}

// TierUsersCount returns the number of users per tier code, including tiers without users
func (a *Manager) TierUsersCount() (map[string]int64, error) {
	rows, err := a.db.Query(a.queries.selectTierUsersCount)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var code string
		var count int64
		if err := rows.Scan(&code, &count); err != nil {
			return nil, err
		}
		counts[code] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

// TierByStripePrice returns a Tier based on the Stripe price ID, or ErrTierNotFound if it does not exist
func (a *Manager) TierByStripePrice(priceID string) (*Tier, error) {
	rows, err := a.db.Query(a.queries.selectTierByPriceID, priceID, priceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return a.readTier(rows)
}

func (a *Manager) readTier(rows *sql.Rows) (*Tier, error) {
	var id, code, name string
	var stripeMonthlyPriceID, stripeYearlyPriceID sql.NullString
	var messagesLimit, messagesExpiryDuration, emailsLimit, callsLimit, reservationsLimit, attachmentFileSizeLimit, attachmentTotalSizeLimit, attachmentExpiryDuration, attachmentBandwidthLimit sql.NullInt64
	if !rows.Next() {
		return nil, ErrTierNotFound
	}
	if err := rows.Scan(&id, &code, &name, &messagesLimit, &messagesExpiryDuration, &emailsLimit, &callsLimit, &reservationsLimit, &attachmentFileSizeLimit, &attachmentTotalSizeLimit, &attachmentExpiryDuration, &attachmentBandwidthLimit, &stripeMonthlyPriceID, &stripeYearlyPriceID); err != nil {
		return nil, err
	} else if err := rows.Err(); err != nil {
		return nil, err
	}
	// When changed, note readUser() as well
	return &Tier{
		ID:                       id,
		Code:                     code,
		Name:                     name,
		MessageLimit:             messagesLimit.Int64,
		MessageExpiryDuration:    time.Duration(messagesExpiryDuration.Int64) * time.Second,
		EmailLimit:               emailsLimit.Int64,
		CallLimit:                callsLimit.Int64,
		ReservationLimit:         reservationsLimit.Int64,
		AttachmentFileSizeLimit:  attachmentFileSizeLimit.Int64,
		AttachmentTotalSizeLimit: attachmentTotalSizeLimit.Int64,
		AttachmentExpiryDuration: time.Duration(attachmentExpiryDuration.Int64) * time.Second,
		AttachmentBandwidthLimit: attachmentBandwidthLimit.Int64,
		StripeMonthlyPriceID:     stripeMonthlyPriceID.String, // May be empty
		StripeYearlyPriceID:      stripeYearlyPriceID.String,  // May be empty
	}, nil
}

// PhoneNumbers returns all phone numbers for the user with the given user ID
func (a *Manager) PhoneNumbers(userID string) ([]string, error) {
	// Primary read: backs GET /account (read-your-writes after a sync event).
	rows, err := a.db.Query(a.queries.selectPhoneNumbers, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	phoneNumbers := make([]string, 0)
	for {
		phoneNumber, err := a.readPhoneNumber(rows)
		if errors.Is(err, ErrPhoneNumberNotFound) {
			break
		} else if err != nil {
			return nil, err
		}
		phoneNumbers = append(phoneNumbers, phoneNumber)
	}
	return phoneNumbers, nil
}

// AddPhoneNumber adds a phone number to the user with the given user ID
func (a *Manager) AddPhoneNumber(userID, phoneNumber string) error {
	if _, err := a.db.Exec(a.queries.insertPhoneNumber, userID, phoneNumber); err != nil {
		if db.IsUniqueConstraintError(err) {
			return ErrPhoneNumberExists
		}
		return err
	}
	return nil
}

// RemovePhoneNumber deletes a phone number from the user with the given user ID
func (a *Manager) RemovePhoneNumber(userID, phoneNumber string) error {
	_, err := a.db.Exec(a.queries.deletePhoneNumber, userID, phoneNumber)
	return err
}

func (a *Manager) readPhoneNumber(rows *sql.Rows) (string, error) {
	var phoneNumber string
	if !rows.Next() {
		return "", ErrPhoneNumberNotFound
	}
	if err := rows.Scan(&phoneNumber); err != nil {
		return "", err
	} else if err := rows.Err(); err != nil {
		return "", err
	}
	return phoneNumber, nil
}

// Emails returns all verified email addresses for the user with the given user ID, each carrying
// whether it is the primary (recovery) address. Because the primary flag is included, callers that
// need it (e.g. the account view) do not need a separate PrimaryEmail call.
func (a *Manager) Emails(userID string) (Emails, error) {
	// Primary read: backs GET /account (read-your-writes after a sync event).
	rows, err := a.db.Query(a.queries.selectEmails, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	emails := make(Emails, 0)
	for {
		email, err := a.readEmail(rows)
		if errors.Is(err, ErrEmailNotFound) {
			break
		} else if err != nil {
			return nil, err
		}
		emails = append(emails, email)
	}
	return emails, nil
}

// AddEmail adds a verified email address to the user with the given user ID
func (a *Manager) AddEmail(userID, email string) error {
	if _, err := a.db.Exec(a.queries.insertEmail, userID, email); err != nil {
		if db.IsUniqueConstraintError(err) {
			return ErrEmailExists
		}
		return err
	}
	return nil
}

// RemoveEmail deletes a verified email address from the user with the given user ID.
// Removing the primary email leaves the account with no primary -- there is deliberately
// no auto-promotion of another verified address; the user is nudged to pick a new one.
//
// Removing an address also drops any outstanding password-reset link (GHSA-m9m8-2vc6-xgv4), but
// only when a row actually went away: the caller doubles as "cancel a pending verification", and
// pending addresses live in user_magic_link, so a cancel must not take a good link with it.
// Not narrowed to the primary address, which would cost a read; reaching this call needs the
// current password, so a locked-out user cannot trip it.
func (a *Manager) RemoveEmail(userID, email string) error {
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		res, err := tx.Exec(a.queries.deleteEmail, userID, email)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return nil // Nothing removed (pending cancel, or not this account's address)
		}
		if _, err := tx.Exec(a.queries.deleteMagicLinkResetPassword, string(MagicLinkKindPasswordReset), userID); err != nil {
			return err
		}
		return nil
	})
}

// PrimaryEmail returns the user's primary (recovery) email address, or an empty string if
// the user has not designated one.
func (a *Manager) PrimaryEmail(userID string) (string, error) {
	var email sql.NullString
	// Primary read: backs GET /account (read-your-writes after a sync event).
	err := a.db.QueryRow(a.queries.selectPrimaryEmail, userID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return email.String, nil
}

// UserIDByPrimaryEmail returns the ID of the (at most one) account for which the given address
// is the primary email. Returns ErrUserNotFound if no account claims it as primary. Used by the
// password-reset request flow to resolve an email identifier to a single account.
func (a *Manager) UserIDByPrimaryEmail(email string) (string, error) {
	var userID string
	err := a.db.ReadOnly().QueryRow(a.queries.selectUserIDByPrimary, email).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	} else if err != nil {
		return "", err
	}
	return userID, nil
}

// PendingEmails returns the user's unverified (pending) email addresses, i.e. addresses with
// an outstanding email-verification magic link.
func (a *Manager) PendingEmails(userID string) ([]string, error) {
	// Primary read: backs GET /account (read-your-writes after a sync event).
	rows, err := a.db.Query(a.queries.selectPendingEmails, string(MagicLinkKindEmailVerify), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	emails := make([]string, 0)
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}
		emails = append(emails, email)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return emails, nil
}

// SetPrimaryEmail marks a verified email address as the user's primary (recovery) email,
// clearing any previous primary in the same transaction. Returns ErrEmailNotFound if the
// address is not verified on the account, or ErrEmailPrimaryElsewhere if it is already the
// primary email on another account (enforced by the global partial unique index).
func (a *Manager) SetPrimaryEmail(userID, email string) error {
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		return a.setPrimaryEmailTx(tx, userID, email)
	})
}

// SetPrimaryEmailAllowUnverified is SetPrimaryEmail for an address the user may not have verified.
// It is added as verified without a verification link, so the caller must know that it is the user's.
func (a *Manager) SetPrimaryEmailAllowUnverified(userID, email string) error {
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(a.queries.deleteMagicLinkEmailVerify, string(MagicLinkKindEmailVerify), userID, email); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.insertEmailIgnore, userID, email); err != nil {
			return err
		}
		return a.setPrimaryEmailTx(tx, userID, email)
	})
}

func (a *Manager) setPrimaryEmailTx(tx *sql.Tx, userID, email string) error {
	if _, err := tx.Exec(a.queries.updateEmailClearPrimary, userID); err != nil {
		return err
	}
	res, err := tx.Exec(a.queries.updateEmailSetPrimary, userID, email)
	if err != nil {
		if db.IsUniqueConstraintError(err) {
			return ErrEmailPrimaryElsewhere
		}
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrEmailNotFound // Address not verified on this account
	}
	// A reset link mailed to the old address is no longer the owner's to receive
	// (GHSA-m9m8-2vc6-xgv4). After the checks above, so a rejected set-primary keeps the link.
	if _, err := tx.Exec(a.queries.deleteMagicLinkResetPassword, string(MagicLinkKindPasswordReset), userID); err != nil {
		return err
	}
	return nil
}

// AddMagicLink generates a fresh magic-link token of the given kind, stores it (hashed, replacing
// any existing link in the same scope), and returns the RAW token for use in the emailed link.
// Only the hash is persisted; the raw token is never stored. email is the address being verified
// for email_verify, and "" for password_reset.
//
// The scope replaced is, for email_verify, the (user_id, email) pair (one pending verification per
// address); for password_reset, the user_id (one active reset per account). The replace-delete and
// the insert run in one transaction so a re-request atomically supersedes the old token.
func (a *Manager) AddMagicLink(kind MagicLinkKind, userID, email string, ttl time.Duration) (string, error) {
	token := generateLinkToken()
	now := time.Now()
	m := &MagicLink{
		TokenHash: hashToken(token),
		Kind:      kind,
		UserID:    userID,
		Email:     email,
		Expires:   now.Add(ttl).Unix(),
		Created:   now.Unix(),
	}
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		switch m.Kind {
		case MagicLinkKindEmailVerify:
			if _, err := tx.Exec(a.queries.deleteMagicLinkEmailVerify, string(MagicLinkKindEmailVerify), m.UserID, m.Email); err != nil {
				return err
			}
		case MagicLinkKindPasswordReset:
			if _, err := tx.Exec(a.queries.deleteMagicLinkResetPassword, string(MagicLinkKindPasswordReset), m.UserID); err != nil {
				return err
			}
		default:
			return ErrInvalidArgument
		}
		if _, err := tx.Exec(a.queries.insertMagicLink, m.TokenHash, string(m.Kind), m.UserID, nullString(m.Email), m.Expires, m.Created); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// MagicLinkByToken looks up a magic link by its raw token (hashing it first). See MagicLinkByHash.
func (a *Manager) MagicLinkByToken(rawToken string) (*MagicLink, error) {
	return a.MagicLinkByHash(hashToken(rawToken))
}

// MagicLinkByHash looks up a magic link by the hex SHA-256 of its raw token, returning
// ErrMagicLinkNotFound if none exists. Callers must assert the returned Kind matches the flow
// they serve and check Expires themselves.
func (a *Manager) MagicLinkByHash(tokenHash string) (*MagicLink, error) {
	var m MagicLink
	var kind string
	var email sql.NullString
	err := a.db.ReadOnly().QueryRow(a.queries.selectMagicLinkByHash, tokenHash).Scan(&m.TokenHash, &kind, &m.UserID, &email, &m.Expires, &m.Created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMagicLinkNotFound
	} else if err != nil {
		return nil, err
	}
	m.Kind = MagicLinkKind(kind)
	m.Email = email.String
	return &m, nil
}

// DeleteMagicLinkByToken deletes a magic link identified by its raw token (single-use consume).
// Used to enforce single use after a reset is performed (email verification deletes the row
// inside VerifyEmail's transaction).
func (a *Manager) DeleteMagicLinkByToken(rawToken string) error {
	_, err := a.db.Exec(a.queries.deleteMagicLinkByHash, hashToken(rawToken))
	return err
}

// DeleteEmailVerification removes any pending email verification for (userID, email). Used when
// an unverified (pending) address is cancelled/deleted from the account.
func (a *Manager) DeleteEmailVerification(userID, email string) error {
	_, err := a.db.Exec(a.queries.deleteMagicLinkEmailVerify, string(MagicLinkKindEmailVerify), userID, email)
	return err
}

// VerifyEmail consumes an email-verification magic link, identified by its raw token: after
// validating the token (kind + expiry), it deletes the link, adds the address to the user's
// verified emails, and -- if the user has no primary email yet and the address is not already
// primary on another account -- promotes the new address to primary. All mutations run in one
// transaction. A primary collision simply leaves the address verified but non-primary. Provisioned
// users never get a primary (the recovery email is meaningless for them -- they can't reset).
// Returns the consumed link.
func (a *Manager) VerifyEmail(rawToken string) (*MagicLink, error) {
	tokenHash := hashToken(rawToken)
	m, err := a.MagicLinkByHash(tokenHash)
	if err != nil {
		return nil, err
	}
	if m.Kind != MagicLinkKindEmailVerify || time.Now().Unix() > m.Expires {
		return nil, ErrMagicLinkNotFound
	}
	err = db.ExecTx(a.db, func(tx *sql.Tx) error {
		// Single use: delete the link, then add the (idempotent) verified address
		if _, err := tx.Exec(a.queries.deleteMagicLinkByHash, tokenHash); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.insertEmailIgnore, m.UserID, m.Email); err != nil {
			return err
		}
		// Promote to primary only if the user has none yet and the address is globally free.
		// We check with SELECTs rather than catching a unique violation, because Postgres aborts
		// the whole transaction on any constraint error (which would undo the verified-email add).
		var primary sql.NullString
		err := tx.QueryRow(a.queries.selectPrimaryEmail, m.UserID).Scan(&primary)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if primary.String != "" {
			return nil // User already has a primary -- leave it
		}
		// If the address is already another account's primary, leave it a verified secondary here
		var ownerUserID string
		if err = tx.QueryRow(a.queries.selectUserIDByPrimary, m.Email).Scan(&ownerUserID); err == nil {
			return nil // Address is primary elsewhere -> not promoted
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err // Real query error
		}
		// Address is globally free -> promote it to this user's primary
		if _, err := tx.Exec(a.queries.updateEmailSetPrimary, m.UserID, m.Email); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// ResetPassword consumes a password-reset magic link, identified by its raw token: after
// validating the token (kind + expiry), it deletes the link and sets the user's password in one
// transaction. Existing access tokens are intentionally left valid (only the password changes).
// Returns ErrMagicLinkNotFound if the token is invalid, expired, not a reset token, or was
// invalidated before the write.
func (a *Manager) ResetPassword(rawToken, newPassword string) error {
	m, err := a.MagicLinkByHash(hashToken(rawToken))
	if err != nil {
		return err
	}
	if m.Kind != MagicLinkKindPasswordReset || time.Now().Unix() > m.Expires {
		return ErrMagicLinkNotFound
	}
	u, err := a.UserByID(m.UserID)
	if err != nil {
		return err
	}
	if u.Provisioned {
		return ErrProvisionedUserChange // Provisioned users get their password from the config file, not reset
	}
	hash, err := HashPassword(newPassword, a.config.BcryptCost)
	if err != nil {
		return err
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		// Consume before writing, and insist the row was still there: the check above read from
		// db.ReadOnly() (a replica, when configured) with bcrypt hashing since, so the link may
		// have been invalidated or already redeemed in between (GHSA-m9m8-2vc6-xgv4).
		res, err := tx.Exec(a.queries.deleteMagicLinkByHash, m.TokenHash)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrMagicLinkNotFound
		}
		return a.changePasswordHashTx(tx, u.Name, hash)
	})
}

// deleteExpiredMagicLinks removes magic links whose expiry has passed. Expiry is also enforced
// on read, so this is purely housekeeping to bound table growth; it runs from the reaper loop.
func (a *Manager) deleteExpiredMagicLinks() error {
	now := time.Now().Unix()
	if _, err := a.db.Exec(a.queries.deleteExpiredMagicLinks, now); err != nil {
		return err
	}
	_, err := a.db.Exec(a.queries.deleteExpiredSignups, now)
	return err
}

// AddSignup stores a pending sign-up for the given username, password and email address, and
// returns the RAW token for use in the emailed link. The account does not exist until the link
// is opened (VerifySignup), so until then there is nothing to log in to. Only the hash of the
// token and the bcrypt hash of the password are persisted.
//
// A pending sign-up with the same username is replaced, so a name cannot be held without a
// mailbox, and signing up again doubles as "send the link again". Returns ErrUserExists if the
// username belongs to an account, and ErrSignupCooldown if a sign-up for the same address was
// stored less than the cooldown ago (so that an address cannot be flooded with mail). Whether
// the address already belongs to an account is deliberately not checked here.
func (a *Manager) AddSignup(username, password, email string, termsAccepted bool, ttl, cooldown time.Duration) (string, error) {
	if !AllowedUsername(username) {
		return "", ErrInvalidArgument
	}
	hash, err := HashPassword(password, a.config.BcryptCost)
	if err != nil {
		return "", err
	}
	token := generateLinkToken()
	now := time.Now()
	var accepted sql.NullInt64
	if termsAccepted {
		accepted = sql.NullInt64{Int64: now.Unix(), Valid: true}
	}
	err = db.ExecTx(a.db, func(tx *sql.Tx) error {
		// Check that the username is free
		var userID string
		if err := tx.QueryRow(a.queries.selectUserIDFromUsername, username).Scan(&userID); err == nil {
			return ErrUserExists
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// Check the cooldown of the address
		var recent int
		if err := tx.QueryRow(a.queries.selectSignupRecentCount, email, now.Add(-cooldown).Unix()).Scan(&recent); err != nil {
			return err
		} else if recent > 0 {
			return ErrSignupCooldown
		}
		// Replace the pending sign-up for the username, if any
		if _, err := tx.Exec(a.queries.deleteSignupByUsername, username); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.insertSignup, hashToken(token), username, hash, email, accepted, now.Add(ttl).Unix(), now.Unix()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// VerifySignup consumes a sign-up link: in one transaction it deletes the pending sign-up,
// creates the account, and adds the address as a verified email. As in VerifyEmail, the address
// becomes the primary email unless it already is another account's primary. Returns
// ErrMagicLinkNotFound if the token is unknown or expired, and ErrUserExists if the username
// was taken in the meantime. Returns the consumed sign-up.
func (a *Manager) VerifySignup(rawToken string) (*Signup, error) {
	tokenHash := hashToken(rawToken)
	var signup *Signup
	err := db.ExecTx(a.db, func(tx *sql.Tx) error {
		// Load the sign-up (from the primary, it may have just been stored), and delete it (single use)
		s, err := a.readSignupTx(tx, tokenHash)
		if err != nil {
			return err
		} else if time.Now().Unix() > s.Expires {
			return ErrMagicLinkNotFound
		}
		if _, err := tx.Exec(a.queries.deleteSignupByHash, tokenHash); err != nil {
			return err
		}
		// Create the account
		if err := a.addUserTx(tx, s.Username, s.Hash, RoleUser, false, s.TermsAccepted); err != nil {
			return err
		}
		var userID string
		if err := tx.QueryRow(a.queries.selectUserIDFromUsername, s.Username).Scan(&userID); err != nil {
			return err
		}
		// Add the verified address, and promote it to primary if it is globally free. We check with
		// a SELECT rather than catching a unique violation, because Postgres aborts the whole
		// transaction on any constraint error.
		if _, err := tx.Exec(a.queries.insertEmailIgnore, userID, s.Email); err != nil {
			return err
		}
		signup = s
		var ownerUserID string
		if err := tx.QueryRow(a.queries.selectUserIDByPrimary, s.Email).Scan(&ownerUserID); err == nil {
			return nil // Address is primary elsewhere -> not promoted
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(a.queries.updateEmailSetPrimary, userID, s.Email); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return signup, nil
}

func (a *Manager) readSignupTx(tx *sql.Tx, tokenHash string) (*Signup, error) {
	var s Signup
	var accepted sql.NullInt64
	err := tx.QueryRow(a.queries.selectSignupByHash, tokenHash).Scan(&s.TokenHash, &s.Username, &s.Hash, &s.Email, &accepted, &s.Expires, &s.Created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMagicLinkNotFound
	} else if err != nil {
		return nil, err
	}
	if accepted.Valid {
		s.TermsAccepted = time.Unix(accepted.Int64, 0)
	}
	return &s, nil
}

func (a *Manager) readEmail(rows *sql.Rows) (*Email, error) {
	var address string
	var primary bool
	if !rows.Next() {
		return nil, ErrEmailNotFound
	}
	if err := rows.Scan(&address, &primary); err != nil {
		return nil, err
	} else if err := rows.Err(); err != nil {
		return nil, err
	}
	return &Email{Address: address, Primary: primary}, nil
}

// ChangeBilling updates a user's billing fields
func (a *Manager) ChangeBilling(username string, billing *Billing) error {
	if _, err := a.db.Exec(a.queries.updateBilling, nullString(billing.StripeCustomerID), nullString(billing.StripeSubscriptionID), nullString(string(billing.StripeSubscriptionStatus)), nullString(string(billing.StripeSubscriptionInterval)), nullInt64(billing.StripeSubscriptionPaidUntil.Unix()), nullInt64(billing.StripeSubscriptionCancelAt.Unix()), username); err != nil {
		return err
	}
	return nil
}

// maybeProvisionUsersAccessAndTokens provisions users, access control entries, and tokens based on the config.
func (a *Manager) maybeProvisionUsersAccessAndTokens() error {
	if !a.config.ProvisionEnabled {
		return nil
	}
	// If there is nothing to provision, remove any previously provisioned items using
	// cheap targeted queries, avoiding the expensive Users() call that loads all users.
	if len(a.config.Users) == 0 && len(a.config.Access) == 0 && len(a.config.Tokens) == 0 {
		return a.removeAllProvisioned()
	}
	// If there are provisioned users, do it the slow way
	existingUsers, err := a.Users()
	if err != nil {
		return err
	}
	provisionUsernames := util.Map(a.config.Users, func(u *User) string {
		return u.Name
	})
	existingTokens, err := a.allProvisionedTokens()
	if err != nil {
		return err
	}
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		if err := a.maybeProvisionUsers(tx, provisionUsernames, existingUsers); err != nil {
			return fmt.Errorf("failed to provision users: %v", err)
		}
		if err := a.maybeProvisionGrants(tx); err != nil {
			return fmt.Errorf("failed to provision grants: %v", err)
		}
		if err := a.maybeProvisionTokens(tx, provisionUsernames, existingTokens); err != nil {
			return fmt.Errorf("failed to provision tokens: %v", err)
		}
		return nil
	})
}

// removeAllProvisioned removes all provisioned users, access entries, and tokens. This is the fast path
// for when there is nothing to provision, avoiding the expensive Users() call.
func (a *Manager) removeAllProvisioned() error {
	return db.ExecTx(a.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(a.queries.deleteUserAccessProvisioned); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.deleteAllProvisionedTokens); err != nil {
			return err
		}
		if _, err := tx.Exec(a.queries.deleteUsersProvisioned); err != nil {
			return err
		}
		return nil
	})
}

// maybeProvisionUsers checks if the users in the config are provisioned, and adds or updates them.
// It also removes users that are provisioned, but not in the config anymore.
func (a *Manager) maybeProvisionUsers(tx *sql.Tx, provisionUsernames []string, existingUsers []*User) error {
	// Remove users that are provisioned, but not in the config anymore
	for _, user := range existingUsers {
		if user.Name == Everyone {
			continue
		} else if user.Provisioned && !util.Contains(provisionUsernames, user.Name) {
			if err := a.removeUserTx(tx, user.Name); err != nil {
				return fmt.Errorf("failed to remove provisioned user %s: %v", user.Name, err)
			}
		}
	}
	// Add or update provisioned users
	for _, user := range a.config.Users {
		if user.Name == Everyone {
			continue
		}
		existingUser, exists := util.Find(existingUsers, func(u *User) bool {
			return u.Name == user.Name
		})
		if !exists {
			if err := a.addUserTx(tx, user.Name, user.Hash, user.Role, true, time.Time{}); err != nil && !errors.Is(err, ErrUserExists) {
				return fmt.Errorf("failed to add provisioned user %s: %v", user.Name, err)
			}
		} else {
			if !existingUser.Provisioned {
				if err := a.changeProvisionedTx(tx, user.Name, true); err != nil {
					return fmt.Errorf("failed to change provisioned status for user %s: %v", user.Name, err)
				}
			}
			if existingUser.Hash != user.Hash {
				if err := a.changePasswordHashTx(tx, user.Name, user.Hash); err != nil {
					return fmt.Errorf("failed to change password for provisioned user %s: %v", user.Name, err)
				}
			}
			if existingUser.Role != user.Role {
				if err := a.changeRoleTx(tx, user.Name, user.Role); err != nil {
					return fmt.Errorf("failed to change role for provisioned user %s: %v", user.Name, err)
				}
			}
		}
	}
	return nil
}

// maybeProvisionGrants removes all provisioned grants, and (re-)adds the grants from the config.
//
// Unlike users and tokens, grants can be just re-added, because they do not carry any state (such as last
// access time) or do not have dependent resources (such as grants or tokens).
func (a *Manager) maybeProvisionGrants(tx *sql.Tx) error {
	// Remove all provisioned grants
	if _, err := tx.Exec(a.queries.deleteUserAccessProvisioned); err != nil {
		return err
	}
	// (Re-)add provisioned grants
	for username, grants := range a.config.Access {
		user, exists := util.Find(a.config.Users, func(u *User) bool {
			return u.Name == username
		})
		if !exists && username != Everyone {
			return fmt.Errorf("user %s is not a provisioned user, refusing to add ACL entry", username)
		} else if user != nil && user.Role == RoleAdmin {
			return fmt.Errorf("adding access control entries is not allowed for admin roles for user %s", username)
		}
		for _, grant := range grants {
			if err := a.resetAccessTx(tx, username, grant.TopicPattern); err != nil {
				return fmt.Errorf("failed to reset access for user %s and topic %s: %v", username, grant.TopicPattern, err)
			}
			if err := a.allowAccessTx(tx, username, grant.TopicPattern, grant.Permission, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *Manager) maybeProvisionTokens(tx *sql.Tx, provisionUsernames []string, existingTokens []*Token) error {
	// Remove tokens that are provisioned, but not in the config anymore
	var provisionTokens []string
	for _, userTokens := range a.config.Tokens {
		for _, token := range userTokens {
			provisionTokens = append(provisionTokens, token.Value)
		}
	}
	for _, existingToken := range existingTokens {
		if !slices.Contains(provisionTokens, existingToken.Value) {
			if _, err := tx.Exec(a.queries.deleteProvisionedToken, existingToken.Value); err != nil {
				return fmt.Errorf("failed to remove provisioned token %s: %v", existingToken.Value, err)
			}
		}
	}
	// (Re-)add provisioned tokens
	for username, tokens := range a.config.Tokens {
		if !slices.Contains(provisionUsernames, username) && username != Everyone {
			return fmt.Errorf("user %s is not a provisioned user, refusing to add tokens", username)
		}
		var userID string
		if err := tx.QueryRow(a.queries.selectUserIDFromUsername, username).Scan(&userID); err != nil {
			return fmt.Errorf("failed to find provisioned user %s for provisioned tokens: %v", username, err)
		}
		for _, token := range tokens {
			if _, err := a.createTokenTx(tx, userID, token.Value, token.Label, time.Unix(0, 0), netip.IPv4Unspecified(), time.Unix(0, 0), 0, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close stops background goroutines and closes the underlying database.
func (a *Manager) Close() error {
	select {
	case <-a.quit:
		// Already closed
	default:
		close(a.quit)
		if a.accessCache != nil {
			a.accessCache.Close()
		}
	}
	return a.db.Close()
}
