//! Read-side helper for the isolated SQLite experiment. No authentication is provided.
use crate::request_store::{RequestStatus, StoreError};
use sqlx::SqlitePool;

#[derive(Debug, PartialEq, Eq)]
pub struct RequestSummary {
    pub id: i64,
    pub kind: String,
    pub provider_id: i64,
    pub created_at: i64,
    pub status: RequestStatus,
}

#[derive(Debug, PartialEq, Eq)]
pub struct RequestPage {
    pub requests: Vec<RequestSummary>,
    pub next_before: Option<i64>,
}

/// The caller must derive profile from an authenticated, authorized session.
/// Pages are ordered by descending ID; concurrent status changes remain visible.
pub async fn list_for_profile(
    pool: &SqlitePool,
    profile: &str,
    before: Option<i64>,
    limit: usize,
) -> Result<RequestPage, StoreError> {
    if profile.is_empty()
        || profile.len() > 128
        || profile.chars().any(char::is_control)
        || before.is_some_and(|id| id <= 0)
        || !(1..=100).contains(&limit)
    {
        return Err(StoreError::InvalidInput);
    }
    let mut rows: Vec<(i64, String, i64, i64, String)> = sqlx::query_as(
        "SELECT id, kind, provider_id, created_at, status FROM experiment_requests WHERE profile=? AND (? IS NULL OR id < ?) ORDER BY id DESC LIMIT ?"
    ).bind(profile).bind(before).bind(before).bind((limit + 1) as i64).fetch_all(pool).await?;
    let has_more = rows.len() > limit;
    rows.truncate(limit);
    let requests: Vec<RequestSummary> = rows
        .into_iter()
        .map(|(id, kind, provider_id, created_at, value)| {
            let status = match value.as_str() {
                "pending" => RequestStatus::PendingApproval,
                "approved" => RequestStatus::Approved,
                "rejected" => RequestStatus::Rejected,
                "cancelled" => RequestStatus::Cancelled,
                _ => return Err(StoreError::Corrupt),
            };
            Ok(RequestSummary {
                id,
                kind,
                provider_id,
                created_at,
                status,
            })
        })
        .collect::<Result<_, StoreError>>()?;
    let next_before = if has_more {
        requests.last().map(|r| r.id)
    } else {
        None
    };
    Ok(RequestPage {
        requests,
        next_before,
    })
}
#[cfg(test)]
mod tests {
    use super::*;
    use crate::request_store::{cancel_pending, install_schema};
    use sqlx::sqlite::SqlitePoolOptions;

    async fn setup() -> SqlitePool {
        let pool = SqlitePoolOptions::new()
            .max_connections(1)
            .connect("sqlite::memory:")
            .await
            .unwrap();
        install_schema(&pool).await.unwrap();
        pool
    }

    async fn insert(pool: &SqlitePool, id: i64, profile: &str) {
        sqlx::query("INSERT INTO experiment_requests(id,profile,kind,provider_id,week_start,created_at,status) VALUES(?,?,'movie',?,0,10,'pending')")
            .bind(id).bind(profile).bind(id).execute(pool).await.unwrap();
    }

    #[tokio::test]
    async fn paging_is_scoped_and_returns_current_status() {
        let pool = setup().await;
        insert(&pool, 1, "alice").await;
        insert(&pool, 2, "alice").await;
        insert(&pool, 3, "bob").await;
        insert(&pool, 4, "alice").await;
        let first = list_for_profile(&pool, "alice", None, 2).await.unwrap();
        assert_eq!(
            first.requests.iter().map(|r| r.id).collect::<Vec<_>>(),
            vec![4, 2]
        );
        assert_eq!(first.next_before, Some(2));
        assert!(cancel_pending(&pool, "alice", 1).await.unwrap());
        insert(&pool, 5, "alice").await;
        let second = list_for_profile(&pool, "alice", first.next_before, 2)
            .await
            .unwrap();
        assert_eq!(second.requests.len(), 1);
        assert_eq!(second.requests[0].id, 1);
        assert_eq!(second.requests[0].status, RequestStatus::Cancelled);
        assert_eq!(second.next_before, None);
        let bob = list_for_profile(&pool, "bob", None, 100).await.unwrap();
        assert_eq!(
            bob.requests.iter().map(|r| r.id).collect::<Vec<_>>(),
            vec![3]
        );
        assert!(
            list_for_profile(&pool, "bob", Some(3), 2)
                .await
                .unwrap()
                .requests
                .is_empty()
        );
    }

    #[tokio::test]
    async fn bounds_and_maximum_row_id() {
        let pool = setup().await;
        insert(&pool, i64::MAX, "max").await;
        assert_eq!(
            list_for_profile(&pool, "max", None, 1)
                .await
                .unwrap()
                .requests[0]
                .id,
            i64::MAX
        );
        for (profile, cursor, limit) in [
            ("", None, 1),
            ("bad\nid", None, 1),
            ("max", Some(0), 1),
            ("max", None, 0),
            ("max", None, 101),
        ] {
            assert!(matches!(
                list_for_profile(&pool, profile, cursor, limit).await,
                Err(StoreError::InvalidInput)
            ));
        }
    }
}
