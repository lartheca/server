//! HTTP `Range` header parsing (RFC 9110 §14), single range only.
//!
//! Video players only ever ask for one range at a time. A multi-range request
//! is answered with the full body, which RFC 9110 allows.

/// An inclusive byte range within a file of known length.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ByteRange {
    pub start: u64,
    pub end: u64, // inclusive
}

impl ByteRange {
    pub fn len(&self) -> u64 {
        self.end - self.start + 1
    }
}

#[derive(Debug, PartialEq, Eq)]
pub enum RangeResult {
    /// No usable Range header: send the whole file (200).
    Full,
    /// Send this part (206).
    Partial(ByteRange),
    /// The range does not overlap the file (416).
    Unsatisfiable,
}

pub fn parse(header: Option<&str>, file_len: u64) -> RangeResult {
    let Some(h) = header else {
        return RangeResult::Full;
    };
    let Some(spec) = h.trim().strip_prefix("bytes=") else {
        return RangeResult::Full; // unknown unit: ignore the header
    };
    if spec.contains(',') {
        return RangeResult::Full;
    }
    let Some((a, b)) = spec.trim().split_once('-') else {
        return RangeResult::Full;
    };
    let (a, b) = (a.trim(), b.trim());

    if file_len == 0 {
        return RangeResult::Unsatisfiable;
    }
    let last = file_len - 1;

    let range = match (a.is_empty(), b.is_empty()) {
        // "bytes=-500": the last 500 bytes.
        (true, false) => {
            let Ok(n) = b.parse::<u64>() else {
                return RangeResult::Full;
            };
            if n == 0 {
                return RangeResult::Unsatisfiable;
            }
            ByteRange {
                start: file_len.saturating_sub(n),
                end: last,
            }
        }
        // "bytes=100-": from 100 to the end.
        (false, true) => {
            let Ok(start) = a.parse::<u64>() else {
                return RangeResult::Full;
            };
            if start > last {
                return RangeResult::Unsatisfiable;
            }
            ByteRange { start, end: last }
        }
        // "bytes=100-199".
        (false, false) => {
            let (Ok(start), Ok(end)) = (a.parse::<u64>(), b.parse::<u64>()) else {
                return RangeResult::Full;
            };
            if start > end {
                return RangeResult::Full; // syntactically invalid: ignore
            }
            if start > last {
                return RangeResult::Unsatisfiable;
            }
            ByteRange {
                start,
                end: end.min(last),
            }
        }
        (true, true) => return RangeResult::Full,
    };
    RangeResult::Partial(range)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn p(start: u64, end: u64) -> RangeResult {
        RangeResult::Partial(ByteRange { start, end })
    }

    #[test]
    fn ranges() {
        let len = 1000;
        assert_eq!(parse(None, len), RangeResult::Full);
        assert_eq!(parse(Some("bytes=0-99"), len), p(0, 99));
        assert_eq!(parse(Some("bytes=900-"), len), p(900, 999));
        assert_eq!(parse(Some("bytes=-100"), len), p(900, 999));
        assert_eq!(parse(Some("bytes=-5000"), len), p(0, 999));
        assert_eq!(parse(Some("bytes=500-5000"), len), p(500, 999));
        assert_eq!(parse(Some("bytes=0-0"), len), p(0, 0));
        assert_eq!(parse(Some(" bytes= 10 - 20 "), len), p(10, 20));
    }

    #[test]
    fn unsatisfiable() {
        assert_eq!(parse(Some("bytes=1000-"), 1000), RangeResult::Unsatisfiable);
        assert_eq!(
            parse(Some("bytes=2000-3000"), 1000),
            RangeResult::Unsatisfiable
        );
        assert_eq!(parse(Some("bytes=-0"), 1000), RangeResult::Unsatisfiable);
        assert_eq!(parse(Some("bytes=0-"), 0), RangeResult::Unsatisfiable);
    }

    #[test]
    fn ignored_headers_mean_full_body() {
        for h in [
            "items=0-1",
            "bytes=0-1,5-9",
            "bytes=abc-",
            "bytes=9-1",
            "bytes=-",
            "bytes",
        ] {
            assert_eq!(parse(Some(h), 1000), RangeResult::Full, "{h}");
        }
    }

    #[test]
    fn len() {
        assert_eq!(ByteRange { start: 10, end: 19 }.len(), 10);
    }
}
