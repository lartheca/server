//! Experimental SQLite request store for a disposable database, not the running server.
//! The caller must authenticate/authorize the profile and supply trusted size estimates.
//! No discovery, acquisition, admin API, PostgreSQL adapter or production migration exists.
use crate::request_policy::{RequestDecision, RequestPolicy, evaluate_request};
use sqlx::{Row, SqlitePool};

#[derive(Debug)]
pub enum StoreError {
    InvalidInput,
    MissingPolicy,
    IdempotencyConflict,
    Corrupt,
    IncompatibleSchema,
    Database(sqlx::Error),
}
impl From<sqlx::Error> for StoreError {
    fn from(value: sqlx::Error) -> Self {
        Self::Database(value)
    }
}

#[derive(Debug)]
pub struct Submission<'a> {
    pub profile: &'a str,
    pub key: &'a str,
    pub kind: &'a str,
    pub provider_id: i64,
    pub trusted_size_bytes: Option<u64>,
    pub now_unix: i64,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RequestStatus {
    PendingApproval,
    Approved,
    Rejected,
    Cancelled,
}

#[derive(Debug, PartialEq, Eq)]
pub enum SubmitResult {
    Created { id: i64, decision: RequestStatus },
    Existing { id: i64, decision: RequestStatus },
    QuotaExceeded,
}

/// Installs an isolated prototype schema. Do not run on a production database.
pub async fn install_schema(pool: &SqlitePool) -> Result<(), StoreError> {
    let mut tx = pool.begin().await?;

    let tables: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name GLOB 'experiment_*'",
    )
    .fetch_one(&mut *tx)
    .await?;
    let version_table: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='experiment_schema'",
    )
    .fetch_one(&mut *tx)
    .await?;
    if tables > 0 && version_table == 0 {
        return Err(StoreError::IncompatibleSchema);
    }
    if version_table != 0 {
        let version: Option<i64> =
            sqlx::query_scalar("SELECT version FROM experiment_schema WHERE singleton=1")
                .fetch_optional(&mut *tx)
                .await?;
        if version != Some(2) {
            return Err(StoreError::IncompatibleSchema);
        }
    }
    for statement in [
        "CREATE TABLE IF NOT EXISTS experiment_schema (singleton INTEGER PRIMARY KEY CHECK(singleton=1), version INTEGER NOT NULL CHECK(version=2))",
        "INSERT OR IGNORE INTO experiment_schema(singleton,version) VALUES(1,2)",
        "CREATE TABLE IF NOT EXISTS experiment_policies (profile TEXT PRIMARY KEY, weekly_limit INTEGER NOT NULL CHECK(weekly_limit BETWEEN 0 AND 4294967295), auto_bytes INTEGER CHECK(auto_bytes IS NULL OR auto_bytes >= 0))",
        "CREATE TABLE IF NOT EXISTS experiment_guards (profile TEXT PRIMARY KEY)",
        "CREATE TABLE IF NOT EXISTS experiment_requests (id INTEGER PRIMARY KEY, profile TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('movie','series')), provider_id INTEGER NOT NULL CHECK(provider_id > 0), week_start INTEGER NOT NULL, created_at INTEGER NOT NULL, status TEXT NOT NULL CHECK(status IN ('pending','approved','rejected','cancelled')), UNIQUE(profile,id))",
        "CREATE TABLE IF NOT EXISTS experiment_keys (profile TEXT NOT NULL, key TEXT NOT NULL, kind TEXT NOT NULL, provider_id INTEGER NOT NULL, size_bytes INTEGER, request_id INTEGER NOT NULL, FOREIGN KEY(profile,request_id) REFERENCES experiment_requests(profile,id), PRIMARY KEY(profile,key))",
        "CREATE UNIQUE INDEX IF NOT EXISTS experiment_active_media ON experiment_requests(profile,kind,provider_id) WHERE status IN ('pending','approved')",
        "CREATE INDEX IF NOT EXISTS experiment_requests_quota ON experiment_requests(profile,week_start)",
    ] {
        sqlx::query(statement).execute(&mut *tx).await?;
    }
    tx.commit().await?;
    Ok(())
}

fn valid_identifier(s: &str) -> bool {
    !s.is_empty() && s.len() <= 128 && !s.chars().any(char::is_control)
}
fn week_start(now: i64) -> Result<i64, StoreError> {
    if !(0..=253_402_300_799).contains(&now) {
        return Err(StoreError::InvalidInput);
    }
    Ok(((now + 259_200) / 604_800) * 604_800 - 259_200)
}
fn status(s: &str) -> Result<RequestStatus, StoreError> {
    match s {
        "pending" => Ok(RequestStatus::PendingApproval),
        "approved" => Ok(RequestStatus::Approved),
        "rejected" => Ok(RequestStatus::Rejected),
        "cancelled" => Ok(RequestStatus::Cancelled),
        _ => Err(StoreError::Corrupt),
    }
}

/// For a trusted administrator only; authorization is deliberately not provided here.
pub async fn set_policy(
    pool: &SqlitePool,
    profile: &str,
    policy: RequestPolicy,
) -> Result<(), StoreError> {
    if !valid_identifier(profile) {
        return Err(StoreError::InvalidInput);
    }
    let auto = policy
        .auto_approve_under_bytes
        .map(i64::try_from)
        .transpose()
        .map_err(|_| StoreError::InvalidInput)?;
    sqlx::query("INSERT INTO experiment_policies(profile,weekly_limit,auto_bytes) VALUES(?,?,?) ON CONFLICT(profile) DO UPDATE SET weekly_limit=excluded.weekly_limit, auto_bytes=excluded.auto_bytes")
        .bind(profile).bind(i64::from(policy.weekly_limit)).bind(auto).execute(pool).await?;
    Ok(())
}

/// Serializes writers before reading policy, duplicates or quota. A duplicate media request
/// is retained while active. Closed requests still count toward their original week's quota.
pub async fn submit(pool: &SqlitePool, input: Submission<'_>) -> Result<SubmitResult, StoreError> {
    if !valid_identifier(input.profile)
        || !valid_identifier(input.key)
        || !matches!(input.kind, "movie" | "series")
        || input.provider_id <= 0
    {
        return Err(StoreError::InvalidInput);
    }
    let week = week_start(input.now_unix)?;
    let size = input
        .trusted_size_bytes
        .filter(|v| *v > 0)
        .map(i64::try_from)
        .transpose()
        .map_err(|_| StoreError::InvalidInput)?;
    let mut tx = pool.begin().await?;
    // The first operation is a write, avoiding a deferred read-to-write upgrade race.
    sqlx::query("INSERT INTO experiment_guards(profile) VALUES(?) ON CONFLICT(profile) DO UPDATE SET profile=excluded.profile")
        .bind(input.profile).execute(&mut *tx).await?;
    if let Some(row) = sqlx::query("SELECT k.kind,k.provider_id,k.size_bytes,r.id,r.status FROM experiment_keys k JOIN experiment_requests r ON r.id=k.request_id AND r.profile=k.profile WHERE k.profile=? AND k.key=?")
        .bind(input.profile).bind(input.key).fetch_optional(&mut *tx).await? {
        let kind: String = row.try_get("kind")?;
        let provider_id: i64 = row.try_get("provider_id")?;
        let old_size: Option<i64> = row.try_get("size_bytes")?;
        if kind != input.kind || provider_id != input.provider_id || old_size != size { return Err(StoreError::IdempotencyConflict); }
        let id = row.try_get("id")?;
        let decision = status(&row.try_get::<String,_>("status")?)?;
        tx.commit().await?;
        return Ok(SubmitResult::Existing { id, decision });
    }
    if let Some(row) = sqlx::query(
        "SELECT id,status FROM experiment_requests WHERE profile=? AND kind=? AND provider_id=? AND status IN ('pending','approved')",
    )
    .bind(input.profile)
    .bind(input.kind)
    .bind(input.provider_id)
    .fetch_optional(&mut *tx)
    .await?
    {
        let id: i64 = row.try_get("id")?;
        let decision = status(&row.try_get::<String, _>("status")?)?;
        sqlx::query("INSERT INTO experiment_keys(profile,key,kind,provider_id,size_bytes,request_id) VALUES(?,?,?,?,?,?)")
            .bind(input.profile).bind(input.key).bind(input.kind).bind(input.provider_id).bind(size).bind(id).execute(&mut *tx).await?;
        tx.commit().await?;
        return Ok(SubmitResult::Existing { id, decision });
    }
    let row =
        sqlx::query("SELECT weekly_limit,auto_bytes FROM experiment_policies WHERE profile=?")
            .bind(input.profile)
            .fetch_optional(&mut *tx)
            .await?
            .ok_or(StoreError::MissingPolicy)?;
    let limit =
        u32::try_from(row.try_get::<i64, _>("weekly_limit")?).map_err(|_| StoreError::Corrupt)?;
    let auto = row
        .try_get::<Option<i64>, _>("auto_bytes")?
        .map(u64::try_from)
        .transpose()
        .map_err(|_| StoreError::Corrupt)?;
    let count: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM experiment_requests WHERE profile=? AND week_start=?",
    )
    .bind(input.profile)
    .bind(week)
    .fetch_one(&mut *tx)
    .await?;
    let used = u32::try_from(count).unwrap_or(u32::MAX);
    let decision = evaluate_request(
        RequestPolicy {
            weekly_limit: limit,
            auto_approve_under_bytes: auto,
        },
        used,
        size.map(|v| v as u64),
    );
    let db_status = match decision {
        RequestDecision::QuotaExceeded => {
            tx.rollback().await?;
            return Ok(SubmitResult::QuotaExceeded);
        }
        RequestDecision::PendingApproval => "pending",
        RequestDecision::AutoApproved => "approved",
    };
    let id = sqlx::query("INSERT INTO experiment_requests(profile,kind,provider_id,week_start,created_at,status) VALUES(?,?,?,?,?,?)")
        .bind(input.profile).bind(input.kind).bind(input.provider_id).bind(week).bind(input.now_unix).bind(db_status)
        .execute(&mut *tx).await?.last_insert_rowid();
    sqlx::query("INSERT INTO experiment_keys(profile,key,kind,provider_id,size_bytes,request_id) VALUES(?,?,?,?,?,?)")
        .bind(input.profile).bind(input.key).bind(input.kind).bind(input.provider_id).bind(size).bind(id).execute(&mut *tx).await?;
    tx.commit().await?;
    Ok(SubmitResult::Created {
        id,
        decision: status(db_status)?,
    })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Review {
    Approve,
    Reject,
}

/// The caller must derive profile from the authenticated owner; there is no auth here.
pub async fn cancel_pending(pool: &SqlitePool, profile: &str, id: i64) -> Result<bool, StoreError> {
    transition_pending(pool, profile, id, "cancelled").await
}

/// Only a trusted administrator may call this. No auth is implemented here.
pub async fn review_pending(
    pool: &SqlitePool,
    profile: &str,
    id: i64,
    review: Review,
) -> Result<bool, StoreError> {
    let target = match review {
        Review::Approve => "approved",
        Review::Reject => "rejected",
    };
    transition_pending(pool, profile, id, target).await
}

async fn transition_pending(
    pool: &SqlitePool,
    profile: &str,
    id: i64,
    target: &str,
) -> Result<bool, StoreError> {
    if !valid_identifier(profile) || id <= 0 {
        return Err(StoreError::InvalidInput);
    }
    let updated = sqlx::query(
        "UPDATE experiment_requests SET status=? WHERE profile=? AND id=? AND status='pending'",
    )
    .bind(target)
    .bind(profile)
    .bind(id)
    .execute(pool)
    .await?;
    Ok(updated.rows_affected() == 1)
}

#[cfg(test)]
mod tests {
    use super::*;
    use sqlx::sqlite::{SqliteConnectOptions, SqlitePoolOptions};
    use std::{
        path::{Path, PathBuf},
        sync::atomic::{AtomicU64, Ordering},
        time::Duration,
    };
    static NEXT: AtomicU64 = AtomicU64::new(0);
    const MONDAY: i64 = 345_600;
    fn path() -> PathBuf {
        let p = std::env::temp_dir().join(format!(
            "lartheca-request-test-{}-{}.db",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::Relaxed)
        ));
        std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&p)
            .unwrap();
        p
    }
    async fn open(path: &Path) -> SqlitePool {
        let opts = SqliteConnectOptions::new()
            .filename(path)
            .foreign_keys(true)
            .busy_timeout(Duration::from_secs(10));
        SqlitePoolOptions::new()
            .max_connections(8)
            .connect_with(opts)
            .await
            .unwrap()
    }
    fn policy(limit: u32) -> RequestPolicy {
        RequestPolicy {
            weekly_limit: limit,
            auto_approve_under_bytes: Some(100),
        }
    }
    fn input<'a>(
        profile: &'a str,
        key: &'a str,
        id: i64,
        size: Option<u64>,
        now: i64,
    ) -> Submission<'a> {
        Submission {
            profile,
            key,
            kind: "movie",
            provider_id: id,
            trusted_size_bytes: size,
            now_unix: now,
        }
    }
    async fn cleanup(pool: SqlitePool, path: PathBuf) {
        pool.close().await;
        std::fs::remove_file(path).unwrap();
    }

    #[tokio::test]
    async fn persistence_dedup_week_and_profile_partition() {
        let path = path();
        let pool = open(&path).await;
        install_schema(&pool).await.unwrap();
        install_schema(&pool).await.unwrap();
        set_policy(&pool, "a", policy(2)).await.unwrap();
        set_policy(&pool, "b", policy(1)).await.unwrap();
        let first = submit(&pool, input("a", "k1", 1, None, MONDAY))
            .await
            .unwrap();
        let id = match first {
            SubmitResult::Created {
                id,
                decision: RequestStatus::PendingApproval,
            } => id,
            other => panic!("{other:?}"),
        };
        assert_eq!(
            submit(&pool, input("a", "k1", 1, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id,
                decision: RequestStatus::PendingApproval
            }
        );
        assert_eq!(
            submit(&pool, input("a", "k2", 1, Some(99), MONDAY))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id,
                decision: RequestStatus::PendingApproval
            }
        );
        assert!(matches!(
            submit(&pool, input("a", "k2", 2, Some(99), MONDAY)).await,
            Err(StoreError::IdempotencyConflict)
        ));
        assert!(matches!(
            submit(&pool, input("b", "k1", 1, Some(99), MONDAY))
                .await
                .unwrap(),
            SubmitResult::Created {
                decision: RequestStatus::Approved,
                ..
            }
        ));
        assert!(matches!(
            submit(&pool, input("a", "k3", 2, Some(100), MONDAY + 604_799))
                .await
                .unwrap(),
            SubmitResult::Created {
                decision: RequestStatus::PendingApproval,
                ..
            }
        ));
        assert_eq!(
            submit(&pool, input("a", "k4", 3, Some(99), MONDAY + 604_799))
                .await
                .unwrap(),
            SubmitResult::QuotaExceeded
        );
        assert!(matches!(
            submit(&pool, input("a", "k4", 3, Some(99), MONDAY + 604_800))
                .await
                .unwrap(),
            SubmitResult::Created {
                decision: RequestStatus::Approved,
                ..
            }
        ));
        assert!(matches!(
            submit(&pool, input("missing", "k", 4, None, MONDAY)).await,
            Err(StoreError::MissingPolicy)
        ));
        pool.close().await;
        let pool = open(&path).await;
        assert_eq!(
            submit(&pool, input("a", "k1", 1, None, MONDAY + 604_800))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id,
                decision: RequestStatus::PendingApproval
            }
        );
        let total: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM experiment_requests")
            .fetch_one(&pool)
            .await
            .unwrap();
        assert_eq!(total, 4);
        cleanup(pool, path).await;
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn concurrent_quota_and_duplicate_requests() {
        let path = path();
        let pool = open(&path).await;
        install_schema(&pool).await.unwrap();
        set_policy(&pool, "quota", policy(3)).await.unwrap();
        let mut jobs = Vec::new();
        for n in 1..=24 {
            let p = pool.clone();
            jobs.push(tokio::spawn(async move {
                let key = format!("key-{n}");
                submit(&p, input("quota", &key, n, None, MONDAY)).await
            }));
        }
        let (mut created, mut rejected) = (0, 0);
        for job in jobs {
            match job.await.unwrap().unwrap() {
                SubmitResult::Created { .. } => created += 1,
                SubmitResult::QuotaExceeded => rejected += 1,
                other => panic!("{other:?}"),
            }
        }
        assert_eq!((created, rejected), (3, 21));
        set_policy(&pool, "dupe", policy(1)).await.unwrap();
        let mut jobs = Vec::new();
        for n in 1..=24 {
            let p = pool.clone();
            jobs.push(tokio::spawn(async move {
                let key = format!("key-{n}");
                submit(&p, input("dupe", &key, 7, None, MONDAY)).await
            }));
        }
        let (mut created, mut existing) = (0, 0);
        for job in jobs {
            match job.await.unwrap().unwrap() {
                SubmitResult::Created { .. } => created += 1,
                SubmitResult::Existing { .. } => existing += 1,
                other => panic!("{other:?}"),
            }
        }
        assert_eq!((created, existing), (1, 23));
        let count: i64 =
            sqlx::query_scalar("SELECT COUNT(*) FROM experiment_keys WHERE profile='dupe'")
                .fetch_one(&pool)
                .await
                .unwrap();
        assert_eq!(count, 24);
        assert_eq!(
            submit(&pool, input("dupe", "another", 8, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::QuotaExceeded
        );
        cleanup(pool, path).await;
    }

    #[tokio::test]
    async fn insertion_failure_rolls_back_quota_and_key() {
        let path = path();
        let pool = open(&path).await;
        install_schema(&pool).await.unwrap();
        set_policy(&pool, "a", policy(1)).await.unwrap();
        sqlx::query("CREATE TRIGGER fail_key BEFORE INSERT ON experiment_keys BEGIN SELECT RAISE(ABORT, 'injected'); END").execute(&pool).await.unwrap();
        assert!(matches!(
            submit(&pool, input("a", "k", 1, None, MONDAY)).await,
            Err(StoreError::Database(_))
        ));
        sqlx::query("DROP TRIGGER fail_key")
            .execute(&pool)
            .await
            .unwrap();
        let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM experiment_requests")
            .fetch_one(&pool)
            .await
            .unwrap();
        assert_eq!(count, 0);
        assert!(matches!(
            submit(&pool, input("a", "k", 1, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::Created { .. }
        ));
        cleanup(pool, path).await;
    }
    #[tokio::test]
    async fn lifecycle_is_scoped_replayable_and_counts_closed_requests() {
        let path = path();
        let pool = open(&path).await;
        install_schema(&pool).await.unwrap();
        set_policy(&pool, "a", policy(2)).await.unwrap();
        let first = submit(&pool, input("a", "k1", 7, None, MONDAY))
            .await
            .unwrap();
        let id = match first {
            SubmitResult::Created { id, .. } => id,
            other => panic!("{other:?}"),
        };
        assert!(!cancel_pending(&pool, "b", id).await.unwrap());
        assert!(
            review_pending(&pool, "a", id, Review::Reject)
                .await
                .unwrap()
        );
        assert!(!cancel_pending(&pool, "a", id).await.unwrap());
        assert_eq!(
            submit(&pool, input("a", "k1", 7, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id,
                decision: RequestStatus::Rejected
            }
        );
        let second = submit(&pool, input("a", "k2", 7, None, MONDAY))
            .await
            .unwrap();
        let id2 = match second {
            SubmitResult::Created { id, .. } => id,
            other => panic!("{other:?}"),
        };
        assert_ne!(id, id2);
        assert!(cancel_pending(&pool, "a", id2).await.unwrap());
        assert_eq!(
            submit(&pool, input("a", "k2", 7, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id: id2,
                decision: RequestStatus::Cancelled
            }
        );
        assert_eq!(
            submit(&pool, input("a", "k3", 7, None, MONDAY))
                .await
                .unwrap(),
            SubmitResult::QuotaExceeded
        );
        let next = submit(&pool, input("a", "k3", 7, None, MONDAY + 604800))
            .await
            .unwrap();
        let id3 = match next {
            SubmitResult::Created { id, .. } => id,
            other => panic!("{other:?}"),
        };
        assert!(
            review_pending(&pool, "a", id3, Review::Approve)
                .await
                .unwrap()
        );
        assert!(!cancel_pending(&pool, "a", id3).await.unwrap());
        assert_eq!(
            submit(&pool, input("a", "k3", 7, None, MONDAY + 604800))
                .await
                .unwrap(),
            SubmitResult::Existing {
                id: id3,
                decision: RequestStatus::Approved
            }
        );
        pool.close().await;
        std::fs::remove_file(path).unwrap();
    }
    #[tokio::test]
    async fn concurrent_review_and_cancel_have_one_winner() {
        let path = path();
        let pool = open(&path).await;
        install_schema(&pool).await.unwrap();
        set_policy(&pool, "a", policy(20)).await.unwrap();
        for n in 1..=20 {
            let key = format!("race-{n}");
            let id = match submit(&pool, input("a", &key, n, None, MONDAY))
                .await
                .unwrap()
            {
                SubmitResult::Created { id, .. } => id,
                other => panic!("{other:?}"),
            };
            let (cancel, review) = tokio::join!(
                cancel_pending(&pool, "a", id),
                review_pending(&pool, "a", id, Review::Approve)
            );
            let (cancel, review) = (cancel.unwrap(), review.unwrap());
            assert_ne!(cancel, review);
            let expected = if cancel {
                RequestStatus::Cancelled
            } else {
                RequestStatus::Approved
            };
            assert_eq!(
                submit(&pool, input("a", &key, n, None, MONDAY))
                    .await
                    .unwrap(),
                SubmitResult::Existing {
                    id,
                    decision: expected
                }
            );
        }
        pool.close().await;
        std::fs::remove_file(path).unwrap();
    }
    #[tokio::test]
    async fn old_schema_is_refused_without_mutation() {
        let path = path();
        let pool = open(&path).await;
        sqlx::query("CREATE TABLE experiment_requests (id INTEGER PRIMARY KEY)")
            .execute(&pool)
            .await
            .unwrap();
        assert!(matches!(
            install_schema(&pool).await,
            Err(StoreError::IncompatibleSchema)
        ));
        let count: i64 = sqlx::query_scalar(
            "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name GLOB 'experiment_*'",
        )
        .fetch_one(&pool)
        .await
        .unwrap();
        assert_eq!(count, 1);
        cleanup(pool, path).await;
    }
}

#[cfg(test)]
mod integrity_tests {
    use super::*;
    use sqlx::sqlite::{SqliteConnectOptions, SqlitePoolOptions};
    #[tokio::test]
    async fn cross_profile_key_is_rejected_and_never_replayed() {
        let opts = SqliteConnectOptions::new()
            .in_memory(true)
            .foreign_keys(true);
        let pool = SqlitePoolOptions::new()
            .max_connections(1)
            .connect_with(opts)
            .await
            .unwrap();
        install_schema(&pool).await.unwrap();
        let policy = RequestPolicy {
            weekly_limit: 1,
            auto_approve_under_bytes: None,
        };
        set_policy(&pool, "a", policy).await.unwrap();
        set_policy(&pool, "b", policy).await.unwrap();
        let item = |profile, key| Submission {
            profile,
            key,
            kind: "movie",
            provider_id: 7,
            trusted_size_bytes: None,
            now_unix: 345_600,
        };
        let id = match submit(&pool, item("b", "b-key")).await.unwrap() {
            SubmitResult::Created { id, .. } => id,
            other => panic!("{other:?}"),
        };
        let sql = "INSERT INTO experiment_keys(profile,key,kind,provider_id,size_bytes,request_id) VALUES('a','bad','movie',7,NULL,?)";
        assert!(sqlx::query(sql).bind(id).execute(&pool).await.is_err());
        sqlx::query("PRAGMA foreign_keys=OFF")
            .execute(&pool)
            .await
            .unwrap();
        sqlx::query(sql).bind(id).execute(&pool).await.unwrap();
        sqlx::query("PRAGMA foreign_keys=ON")
            .execute(&pool)
            .await
            .unwrap();
        assert!(matches!(
            submit(&pool, item("a", "bad")).await,
            Err(StoreError::Database(_))
        ));
        let count: i64 =
            sqlx::query_scalar("SELECT COUNT(*) FROM experiment_requests WHERE profile='a'")
                .fetch_one(&pool)
                .await
                .unwrap();
        assert_eq!(count, 0);
    }
}
