// Package metrics defines the Prometheus metrics exposed by the ntfy server, and registers them
// with the default Prometheus registry on import. It is decoupled from the ntfy server, so that
// call sites can update metrics without depending on the server package.
package metrics

import (
	"database/sql"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Collectors for all metrics exposed by the server.
//
// These are never nil, so that call sites can update them unconditionally. If metrics are
// disabled, the server never mounts the /metrics handler, and the values are simply never read.
var (
	MessagesPublishedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_messages_published_success",
	})
	MessagesPublishedFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_messages_published_failure",
	})
	MessagesCached = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_messages_cached_total",
	})
	MessagePublishDurationMillis = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_message_publish_duration_ms",
	})
	FirebasePublishedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_firebase_published_success",
	})
	FirebasePublishedFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_firebase_published_failure",
	})
	FirebaseDeviceSends = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_firebase_device_sends_total", // Sends to registered devices, by platform and result (ok, unregistered, quota_exceeded, ...)
	}, []string{"platform", "result"})
	FirebaseDeviceRegistrations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_firebase_device_registrations_total", // By platform and result (created, updated, fid_changed, conflict, invalid, limited)
	}, []string{"platform", "result"})
	FirebaseDeviceAccessDenied = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_firebase_device_access_denied_total", // Devices not sent to, since their user cannot read the topic
	}, []string{"platform"})
	FirebaseDevicesPerMessage = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "ntfy_firebase_devices_per_message", // Devices a message may go to (they get the event and may read the topic), for messages whose topic has devices
		Buckets: []float64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 5000, 25000, 100000},
	})
	FirebaseDeviceQueueDepth = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_firebase_device_queue_depth", // Sends waiting for a worker, across all workers
	})
	FirebaseDeviceQueueWaitSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "ntfy_firebase_device_queue_wait_seconds", // From queued to taken by a worker; up to the job TTL (10m), beyond it the send expires
		Buckets: []float64{0.001, 0.01, 0.1, 0.5, 1, 5, 15, 60, 300, 600},
	})
	FirebaseDeviceSendDurationSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "ntfy_firebase_device_send_duration_seconds", // One FCM call with the SDK's retries; up to the send timeout (10s)
		Buckets: []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
	})
	FirebaseDeviceLookupDurationSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "ntfy_firebase_device_lookup_duration_seconds", // The target query, which runs on every publish
		Buckets: []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
	})
	FirebaseLimited = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_firebase_limited_total", // Not sent to Firebase by the per-visitor or per-topic limit
	})
	EmailsPublishedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_emails_sent_success",
	})
	EmailsPublishedFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_emails_sent_failure",
	})
	EmailsReceivedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_emails_received_success",
	})
	EmailsReceivedFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_emails_received_failure",
	})
	CallsMadeSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_calls_made_success",
	})
	CallsMadeFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_calls_made_failure",
	})
	UnifiedPushPublishedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_unifiedpush_published_success",
	})
	MatrixPublishedSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_matrix_published_success",
	})
	MatrixPublishedFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_matrix_published_failure",
	})
	AttachmentsTotalSize = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_attachments_total_size",
	})
	Visitors = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_visitors_total",
	})
	Users = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_users_total",
	})
	Devices = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_devices_total", // Devices in the Firebase device registry; set by the cluster leader only
	})
	DevicesByDelivery = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ntfy_devices_by_delivery_total", // ntfy_devices_total split up; delivery follows requested_delivery as apps switch
	}, []string{"platform", "requested_delivery", "delivery"})
	DevicesDeliveryMismatch = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ntfy_devices_delivery_mismatch_total", // Older than a day and registered in the last day, yet not on their requested delivery (a failed switch, or the app setting)
	}, []string{"platform", "requested_delivery", "delivery"})
	DevicesReceived = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ntfy_devices_received_total", // Devices registered in the last day, by what FCM path they got messages on (none, topic, device, both, unreported)
	}, []string{"platform", "delivery", "received"})
	DevicesByVersion = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ntfy_devices_by_version_total", // By app version; the most common ones per platform, the rest as "other"
	}, []string{"platform", "version"})
	Subscribers = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_subscribers_total",
	})
	Topics = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_topics_total",
	})
	TopicsUnifiedPush = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_topics_unifiedpush_total",
	})
	HTTPRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_http_requests_total",
	}, []string{"http_code", "ntfy_code", "http_method"})
	ClusterPeers = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_cluster_peers",
	})
	ClusterMessagesForwarded = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_cluster_messages_forwarded_total",
	})
	ClusterBatchesSent = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_cluster_batches_sent_total",
	})
	ClusterSendErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_cluster_send_errors_total", // Per peer API path (cluster.MessagePath, ...)
	}, []string{"path"})
	ClusterQueueDropped = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_cluster_queue_dropped_total",
	})
	ClusterMessagesWasted = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_cluster_messages_wasted_total",
	})
	ClusterLeader = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_cluster_leader",
	})
	ClusterPeerBatchesSent = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_cluster_peer_batches_sent_total", // Per peer, result "ok" or "error": a link that only fails shows up here
	}, []string{"peer", "result"})
	ClusterPeerBatchesReceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ntfy_cluster_peer_batches_received_total",
	}, []string{"peer"})
	ClusterPeerLastSendSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ntfy_cluster_peer_last_send_success_timestamp_seconds",
	}, []string{"peer"})
	TailMessagesLagSeconds = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ntfy_tail_messages_lag_seconds", // Age of the newest message of the last read; well above the write delay means it is behind
	})
	TailMessagesRead = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_tail_messages_read_total",
	})
	TailMessagesMissed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ntfy_tail_messages_missed_total", // Sent by the tail, per subscriber that had missed it
	})
	dbPools = newDBPoolCollector() // Read through SetDBPoolsFunc
)

// init registers all collectors with the default Prometheus registry. Registration is
// unconditional: the collectors are only ever exposed if the server mounts the /metrics handler,
// so there is nothing to be gained by tying registration to the config.
func init() {
	prometheus.MustRegister(
		MessagesPublishedSuccess,
		MessagesPublishedFailure,
		MessagesCached,
		MessagePublishDurationMillis,
		FirebasePublishedSuccess,
		FirebasePublishedFailure,
		FirebaseLimited,
		FirebaseDeviceSends,
		FirebaseDeviceRegistrations,
		FirebaseDeviceAccessDenied,
		FirebaseDevicesPerMessage,
		FirebaseDeviceQueueDepth,
		FirebaseDeviceQueueWaitSeconds,
		FirebaseDeviceSendDurationSeconds,
		FirebaseDeviceLookupDurationSeconds,
		EmailsPublishedSuccess,
		EmailsPublishedFailure,
		EmailsReceivedSuccess,
		EmailsReceivedFailure,
		CallsMadeSuccess,
		CallsMadeFailure,
		UnifiedPushPublishedSuccess,
		MatrixPublishedSuccess,
		MatrixPublishedFailure,
		AttachmentsTotalSize,
		ClusterPeers,
		ClusterMessagesForwarded,
		ClusterBatchesSent,
		ClusterSendErrors,
		ClusterQueueDropped,
		ClusterMessagesWasted,
		ClusterLeader,
		ClusterPeerBatchesSent,
		ClusterPeerBatchesReceived,
		ClusterPeerLastSendSuccess,
		TailMessagesLagSeconds,
		TailMessagesRead,
		TailMessagesMissed,
		Visitors,
		Users,
		Devices,
		DevicesByDelivery,
		DevicesDeliveryMismatch,
		DevicesReceived,
		DevicesByVersion,
		Subscribers,
		Topics,
		TopicsUnifiedPush,
		HTTPRequests,
		dbPools,
	)
}

// DBPool is one database connection pool's statistics: the primary's or a replica's
type DBPool struct {
	Role  string // db.PoolRolePrimary or db.PoolRoleReplica
	Addr  string // "host:port"
	Up    bool   // The last health check of the pool's database succeeded
	Stats sql.DBStats

	PingDuration time.Duration // How long the last health check ping took
}

// SetDBPoolsFunc sets the function that the ntfy_db_* metrics read their values from on
// every scrape; nil (the default) reports no pools
func SetDBPoolsFunc(fn func() []*DBPool) {
	dbPools.fn.Store(&fn)
}

// dbPoolCollector exports the database connection pools' statistics. It reads them at scrape
// time rather than on a timer, so the in-use count is as fresh as the scrape, and a burst that
// exhausts a pool between two scrapes still shows up in the wait counters.
type dbPoolCollector struct {
	fn      atomic.Pointer[func() []*DBPool]
	metrics []*dbPoolMetric
}

// dbPoolMetric is one ntfy_db_* metric: its description, and how to read it from a pool
type dbPoolMetric struct {
	desc      *prometheus.Desc
	valueType prometheus.ValueType
	value     func(pool *DBPool) float64
}

func newDBPoolCollector() *dbPoolCollector {
	return &dbPoolCollector{
		metrics: []*dbPoolMetric{
			newDBPoolMetric("ntfy_db_up", "1 if the last health check of the pool's database (a ping every 30s) succeeded, 0 if not, per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				if pool.Up {
					return 1
				}
				return 0
			}),
			newDBPoolMetric("ntfy_db_ping_seconds", "How long the last health check ping took (every 30s), including any wait for a free connection, per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				return pool.PingDuration.Seconds()
			}),
			newDBPoolMetric("ntfy_db_pool_connections_max", "Maximum open database connections (pool_max_conns), per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				return float64(pool.Stats.MaxOpenConnections)
			}),
			newDBPoolMetric("ntfy_db_pool_connections_open", "Open database connections, in use or idle, per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				return float64(pool.Stats.OpenConnections)
			}),
			newDBPoolMetric("ntfy_db_pool_connections_in_use", "Database connections currently in use, per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				return float64(pool.Stats.InUse)
			}),
			newDBPoolMetric("ntfy_db_pool_connections_idle", "Idle database connections, per pool", prometheus.GaugeValue, func(pool *DBPool) float64 {
				return float64(pool.Stats.Idle)
			}),
			newDBPoolMetric("ntfy_db_pool_waits_total", "Times a query had to wait for a free database connection, per pool", prometheus.CounterValue, func(pool *DBPool) float64 {
				return float64(pool.Stats.WaitCount)
			}),
			newDBPoolMetric("ntfy_db_pool_wait_seconds_total", "Total time spent waiting for a free database connection, per pool", prometheus.CounterValue, func(pool *DBPool) float64 {
				return pool.Stats.WaitDuration.Seconds()
			}),
		},
	}
}

func newDBPoolMetric(name, help string, valueType prometheus.ValueType, value func(pool *DBPool) float64) *dbPoolMetric {
	return &dbPoolMetric{
		desc:      prometheus.NewDesc(name, help, []string{"role", "host"}, nil),
		valueType: valueType,
		value:     value,
	}
}

// Describe implements prometheus.Collector
func (c *dbPoolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, m := range c.metrics {
		ch <- m.desc
	}
}

// Collect implements prometheus.Collector
func (c *dbPoolCollector) Collect(ch chan<- prometheus.Metric) {
	fn := c.fn.Load()
	if fn == nil || *fn == nil {
		return
	}
	for _, pool := range (*fn)() {
		for _, m := range c.metrics {
			ch <- prometheus.MustNewConstMetric(m.desc, m.valueType, m.value(pool), pool.Role, pool.Addr)
		}
	}
}
