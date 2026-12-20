package device

import (
	"database/sql"
	"errors"
	"time"

	"heckel.io/ntfy/v2/db"
	"heckel.io/ntfy/v2/util"
)

const (
	idPrefix = "d_"
	idLength = 26 // Includes the prefix: 24 random characters
)

// Store holds the database connection and queries for registered devices.
type Store struct {
	db      *db.DB
	queries queries
}

// queries holds the database-specific SQL queries.
type queries struct {
	selectDeviceByID            string
	selectDeviceByFID           string
	selectDeviceCount           string
	selectDeviceCountByDelivery string
	selectTargetsForTopic       string
	insertDevice                string
	updateDevice                string
	deleteDevice                string
	deleteDeviceWithFID         string
	deleteOtherDevicesWithFID   string
	insertDeviceTopic           string
	deleteDeviceTopicAll        string
}

// Create adds a new device with its topics, ignoring d.ID, and returns its new ID and the delivery the
// server wants for it (d.RequestedDelivery). If another row got the FID since the caller's Lookup, it
// returns ErrExists.
func (s *Store) Create(d *Device) (id string, requestedDelivery string, err error) {
	id = util.RandomStringPrefix(idPrefix, idLength)
	err = db.ExecTx(s.db, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		if _, err := tx.Exec(s.queries.insertDevice, id, d.FID, d.Platform, d.Version, d.UserID, d.LastIP, d.RequestedDelivery, d.Delivery, now, now); err != nil {
			if db.IsUniqueConstraintError(err) {
				return ErrExists
			}
			return err
		}
		return s.insertDeviceTopicsTx(tx, id, d.Topics)
	})
	if err != nil {
		return "", "", err
	}
	return id, d.RequestedDelivery, nil
}

// Update updates the device d.ID (as found by Lookup) and replaces its topics. It returns the delivery the
// server wants for it, which an update never overwrites. If the row was deleted since the caller's Lookup,
// it returns ErrNotFound; if another registration takes the FID at the same time, ErrExists.
func (s *Store) Update(d *Device) (requestedDelivery string, err error) {
	err = db.ExecTx(s.db, func(tx *sql.Tx) error {
		// The FID is unique: if another row holds it (the FID moved to this device ID), that row goes
		if err := s.deleteOtherDevicesWithFIDTx(tx, d.FID, d.ID); err != nil {
			return err
		}
		now := time.Now().Unix()
		if err := tx.QueryRow(s.queries.updateDevice, d.FID, d.Platform, d.Version, d.UserID, d.LastIP, d.Delivery, now, d.ID).Scan(&requestedDelivery); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		// Replace all topics
		if _, err := tx.Exec(s.queries.deleteDeviceTopicAll, d.ID); err != nil {
			return err
		}
		return s.insertDeviceTopicsTx(tx, d.ID, d.Topics)
	})
	if err != nil && (db.IsUniqueConstraintError(err) || db.IsDeadlockError(err)) {
		return "", ErrExists // Taken between the delete and the update, or two devices swapping FIDs
	} else if err != nil {
		return "", err
	}
	return requestedDelivery, nil
}

// Lookup returns the ID of the row a registration with the given ID and FID updates, or "" if it
// creates a new one: the row with the given ID, else the row that already has the FID (holding the
// FID proves the device, as it does for sending). It also returns the FID that row has now.
func (s *Store) Lookup(id, fid string) (existingID string, existingFID string, err error) {
	if id != "" {
		if err := s.db.QueryRow(s.queries.selectDeviceByID, id).Scan(&existingID, &existingFID); err == nil {
			return existingID, existingFID, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	if fid == "" {
		return "", "", nil
	}
	if err := s.db.QueryRow(s.queries.selectDeviceByFID, fid).Scan(&existingID, &existingFID); errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	} else if err != nil {
		return "", "", err
	}
	return existingID, existingFID, nil
}

// Remove deletes the device with the given ID and its topics. The device row goes first, as in Update, so
// concurrent transactions lock rows in the same order and don't deadlock on Postgres. Topic rows are deleted
// explicitly: SQLite only enforces ON DELETE CASCADE on connections that enabled foreign keys.
func (s *Store) Remove(id string) error {
	return db.ExecTx(s.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(s.queries.deleteDevice, id); err != nil {
			return err
		}
		_, err := tx.Exec(s.queries.deleteDeviceTopicAll, id)
		return err
	})
}

// RemoveWithFID deletes the device with the given ID and its topics, but only if it still has the given FID:
// a dead FID must not delete a device that registered a new one since the send. The device row goes first,
// as in Remove.
func (s *Store) RemoveWithFID(id, fid string) error {
	return db.ExecTx(s.db, func(tx *sql.Tx) error {
		var deleted string
		if err := tx.QueryRow(s.queries.deleteDeviceWithFID, id, fid).Scan(&deleted); errors.Is(err, sql.ErrNoRows) {
			return nil // Gone, or registered a new FID since the send
		} else if err != nil {
			return err
		}
		_, err := tx.Exec(s.queries.deleteDeviceTopicAll, deleted)
		return err
	})
}

// TargetsForTopic returns the devices registered for the given topic that get per-device sends, read from a
// replica. Sends follow what the app reported (delivery), not what the server wants, so a
// device is only sent to by FID once it said it left its FCM topics.
func (s *Store) TargetsForTopic(topic string) ([]*Target, error) {
	rows, err := s.db.ReadOnly().Query(s.queries.selectTargetsForTopic, topic, DeliveryDevice)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make([]*Target, 0)
	for rows.Next() {
		t := &Target{}
		if err := rows.Scan(&t.DeviceID, &t.FID, &t.Platform, &t.UserID, &t.UserName, &t.UserRole, &t.UserSyncTopic); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

// Count returns the number of registered devices
func (s *Store) Count() (int, error) {
	var count int
	if err := s.db.QueryRow(s.queries.selectDeviceCount).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// CountByDelivery returns the number of registered devices per platform, requested delivery and delivery
func (s *Store) CountByDelivery() ([]*DeliveryCount, error) {
	rows, err := s.db.Query(s.queries.selectDeviceCountByDelivery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make([]*DeliveryCount, 0)
	for rows.Next() {
		c := &DeliveryCount{}
		if err := rows.Scan(&c.Platform, &c.RequestedDelivery, &c.Delivery, &c.Count); err != nil {
			return nil, err
		}
		counts = append(counts, c)
	}
	return counts, rows.Err()
}

func (s *Store) insertDeviceTopicsTx(tx *sql.Tx, id string, topics []string) error {
	for _, topic := range topics {
		if _, err := tx.Exec(s.queries.insertDeviceTopic, id, topic); err != nil {
			return err
		}
	}
	return nil
}

// deleteOtherDevicesWithFIDTx deletes the rows other than id that hold the FID, and their topics,
// in the same order as Remove (see there)
func (s *Store) deleteOtherDevicesWithFIDTx(tx *sql.Tx, fid, id string) error {
	rows, err := tx.Query(s.queries.deleteOtherDevicesWithFID, fid, id)
	if err != nil {
		return err
	}
	ids := make([]string, 0)
	for rows.Next() {
		var deleted string
		if err := rows.Scan(&deleted); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, deleted)
	}
	if err := rows.Close(); err != nil {
		return err
	} else if err := rows.Err(); err != nil {
		return err
	}
	for _, deleted := range ids {
		if _, err := tx.Exec(s.queries.deleteDeviceTopicAll, deleted); err != nil {
			return err
		}
	}
	return nil
}
