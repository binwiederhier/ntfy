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
	selectDeviceIDByID       string
	selectDeviceIDByFCMToken string
	selectDeviceCount        string
	selectTargetsForTopic    string
	insertDevice             string
	updateDevice             string
	deleteDevice             string
	deleteDeviceWithToken    string
	deleteDeviceByFCMToken   string
	insertDeviceTopic        string
	deleteDeviceTopicAll     string
	// Topic rows are deleted explicitly, not by ON DELETE CASCADE: SQLite enforces foreign keys only on
	// connections that enabled them, which is not every pooled connection
	deleteDeviceTopicByFCMToken string
	deleteDeviceTopicWithToken  string
}

// Register creates or updates a device and replaces its topics. It returns the device's ID and the delivery
// the server wants for it (fcm_delivery_server). The ID may differ from d.ID: see Lookup for which row a
// registration updates. d.DeliveryServer is only stored for a new row; a registration never overwrites it.
func (s *Store) Register(d *Device) (id string, deliveryServer string, err error) {
	err = db.ExecTx(s.db, func(tx *sql.Tx) error {
		id, err = s.lookupTx(tx, d.ID, d.FCMToken)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		if id == "" {
			id = util.RandomStringPrefix(idPrefix, idLength)
			deliveryServer = d.DeliveryServer
			if _, err := tx.Exec(s.queries.insertDevice, id, d.FCMToken, d.Platform, d.Version, d.UserID, d.LastIP, d.DeliveryServer, d.DeliveryClient, now, now); err != nil {
				return err
			}
		} else {
			// The token is unique: if another row holds it (the device's token moved), that row goes
			if _, err := tx.Exec(s.queries.deleteDeviceTopicByFCMToken, d.FCMToken, id); err != nil {
				return err
			} else if _, err := tx.Exec(s.queries.deleteDeviceByFCMToken, d.FCMToken, id); err != nil {
				return err
			}
			if err := tx.QueryRow(s.queries.updateDevice, d.FCMToken, d.Platform, d.Version, d.UserID, d.LastIP, d.DeliveryClient, now, id).Scan(&deliveryServer); err != nil {
				return err
			}
		}
		// Replace all topics
		if _, err := tx.Exec(s.queries.deleteDeviceTopicAll, id); err != nil {
			return err
		}
		for _, topic := range d.Topics {
			if _, err := tx.Exec(s.queries.insertDeviceTopic, id, topic); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return id, deliveryServer, nil
}

// Lookup returns the ID of the row a registration with the given ID and FCM token would update,
// or "" if it would create a new one
func (s *Store) Lookup(id, fcmToken string) (string, error) {
	return db.QueryTx(s.db, func(tx *sql.Tx) (string, error) {
		return s.lookupTx(tx, id, fcmToken)
	})
}

// Remove deletes the device with the given ID and its topics
func (s *Store) Remove(id string) error {
	return db.ExecTx(s.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(s.queries.deleteDeviceTopicAll, id); err != nil {
			return err
		}
		_, err := tx.Exec(s.queries.deleteDevice, id)
		return err
	})
}

// RemoveWithToken deletes the device with the given ID and its topics, but only if it still has the given
// token: a dead token must not delete a device that registered a new one since the send
func (s *Store) RemoveWithToken(id, fcmToken string) error {
	return db.ExecTx(s.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(s.queries.deleteDeviceTopicWithToken, id, fcmToken); err != nil {
			return err
		}
		_, err := tx.Exec(s.queries.deleteDeviceWithToken, id, fcmToken)
		return err
	})
}

// TargetsForTopic returns the devices registered for the given topic that get token sends, read from a
// replica. Sends follow what the app reported (fcm_delivery_client), not what the server wants, so a
// device is only sent to by token once it said it left its FCM topics.
func (s *Store) TargetsForTopic(topic string) ([]*Target, error) {
	rows, err := s.db.ReadOnly().Query(s.queries.selectTargetsForTopic, topic, DeliveryToken)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make([]*Target, 0)
	for rows.Next() {
		t := &Target{}
		if err := rows.Scan(&t.DeviceID, &t.FCMToken, &t.Platform, &t.UserID); err != nil {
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

// lookupTx finds the row a registration updates: the row with the given ID, else the row that
// already has the token (holding the token proves the device, as it does for sending)
func (s *Store) lookupTx(tx *sql.Tx, id, fcmToken string) (string, error) {
	if id != "" {
		var existing string
		if err := tx.QueryRow(s.queries.selectDeviceIDByID, id).Scan(&existing); err == nil {
			return existing, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if fcmToken == "" {
		return "", nil
	}
	var existing string
	if err := tx.QueryRow(s.queries.selectDeviceIDByFCMToken, fcmToken).Scan(&existing); errors.Is(err, sql.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return existing, nil
}
