//! Experimental, pure request policy. Not connected to the server API.
//!
//! The caller must authenticate and authorize the profile, resolve duplicates,
//! count admitted requests in the configured week and persist the new request
//! in one serializable transaction. This module alone cannot enforce a quota.
//! Recheck a provisional approval when a candidate is selected or changed.

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RequestPolicy {
    /// Maximum new, nonduplicate requests in the configured weekly window.
    pub weekly_limit: u32,
    /// Strict upper bound in bytes; None disables automatic approval.
    pub auto_approve_under_bytes: Option<u64>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RequestDecision {
    QuotaExceeded,
    PendingApproval,
    AutoApproved,
}

/// Evaluates a new request against a count obtained within the same transaction.
/// `used_this_week` includes pending and approved nonduplicate requests.
/// A candidate size must be verified; unknown or zero size remains pending.
#[must_use]
pub fn evaluate_request(
    policy: RequestPolicy,
    used_this_week: u32,
    candidate_size_bytes: Option<u64>,
) -> RequestDecision {
    if used_this_week >= policy.weekly_limit {
        return RequestDecision::QuotaExceeded;
    }
    match (policy.auto_approve_under_bytes, candidate_size_bytes) {
        (Some(limit), Some(size)) if size > 0 && size < limit => RequestDecision::AutoApproved,
        _ => RequestDecision::PendingApproval,
    }
}

#[cfg(test)]
mod tests {
    use super::{RequestDecision, RequestPolicy, evaluate_request};

    const LIMIT: u64 = 15_000_000_000;

    fn policy() -> RequestPolicy {
        RequestPolicy {
            weekly_limit: 3,
            auto_approve_under_bytes: Some(LIMIT),
        }
    }

    #[test]
    fn quota_applies_before_automatic_approval() {
        for used in [0, 1, 2] {
            assert_eq!(
                evaluate_request(policy(), used, Some(1)),
                RequestDecision::AutoApproved
            );
        }
        for used in [3, 4, u32::MAX] {
            assert_eq!(
                evaluate_request(policy(), used, Some(1)),
                RequestDecision::QuotaExceeded
            );
        }
    }

    #[test]
    fn approval_threshold_is_strict_and_requires_known_positive_size() {
        assert_eq!(
            evaluate_request(policy(), 0, Some(LIMIT - 1)),
            RequestDecision::AutoApproved
        );
        for size in [None, Some(0), Some(LIMIT), Some(LIMIT + 1), Some(u64::MAX)] {
            assert_eq!(
                evaluate_request(policy(), 0, size),
                RequestDecision::PendingApproval
            );
        }
    }

    #[test]
    fn disabling_auto_approval_keeps_a_request_pending() {
        let p = RequestPolicy {
            weekly_limit: 3,
            auto_approve_under_bytes: None,
        };
        assert_eq!(
            evaluate_request(p, 0, Some(1)),
            RequestDecision::PendingApproval
        );
    }

    #[test]
    fn zero_quota_and_zero_threshold_are_fail_closed() {
        let no_quota = RequestPolicy {
            weekly_limit: 0,
            auto_approve_under_bytes: Some(LIMIT),
        };
        let no_auto = RequestPolicy {
            weekly_limit: 1,
            auto_approve_under_bytes: Some(0),
        };
        assert_eq!(
            evaluate_request(no_quota, 0, Some(1)),
            RequestDecision::QuotaExceeded
        );
        assert_eq!(
            evaluate_request(no_auto, 0, Some(1)),
            RequestDecision::PendingApproval
        );
    }
}
