//! Lartheca tickets: the server's iroh address plus, optionally, a one-time
//! token, encoded as `lartheca…` strings (postcard + base32 through
//! `iroh-tickets`).

use std::fmt;

use iroh::EndpointAddr;
use iroh_tickets::{ParseError, Ticket};
use serde::{Deserialize, Serialize};

const TOKEN_MIN: usize = 16;
const TOKEN_MAX: usize = 128;

/// What a ticket is for; tells the client which flow to start.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum TicketPurpose {
    /// Just the server's address, no token.
    Server,
    /// First administrator setup.
    Bootstrap,
    /// Pairing a new device to an existing account.
    Device,
    /// Inviting a new user.
    Invite,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LarthecaTicket {
    pub addr: EndpointAddr,
    pub token: Option<String>,
    pub purpose: TicketPurpose,
}

/// Versioned wire format. New versions are added as new variants; existing
/// ones are never changed.
#[derive(Serialize, Deserialize)]
enum Wire {
    V1 {
        addr: EndpointAddr,
        token: Option<String>,
        purpose: TicketPurpose,
    },
}

impl Ticket for LarthecaTicket {
    const KIND: &'static str = "lartheca";

    fn encode_bytes(&self) -> Vec<u8> {
        // Serializing owned, plain data into a Vec cannot fail.
        postcard::to_stdvec(&Wire::V1 {
            addr: self.addr.clone(),
            token: self.token.clone(),
            purpose: self.purpose,
        })
        .expect("postcard serialization into a Vec")
    }

    fn decode_bytes(bytes: &[u8]) -> Result<Self, ParseError> {
        let Wire::V1 {
            addr,
            token,
            purpose,
        } = postcard::from_bytes(bytes)
            .map_err(|_| ParseError::verification_failed("not a Lartheca ticket"))?;
        Ok(Self {
            addr,
            token,
            purpose,
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum TicketError {
    /// The token is not 16 to 128 characters of `[A-Za-z0-9_-]`.
    InvalidToken,
}

impl fmt::Display for TicketError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidToken => write!(
                f,
                "ticket token must be {TOKEN_MIN} to {TOKEN_MAX} characters of [A-Za-z0-9_-]"
            ),
        }
    }
}

impl std::error::Error for TicketError {}

/// Checks that a ticket token is 16 to 128 characters of `[A-Za-z0-9_-]`.
pub fn validate_token(token: &str) -> Result<(), TicketError> {
    let ok = (TOKEN_MIN..=TOKEN_MAX).contains(&token.len())
        && token
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-');
    if ok {
        Ok(())
    } else {
        Err(TicketError::InvalidToken)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use iroh::{EndpointAddr, SecretKey};
    use iroh_tickets::Ticket;

    fn addr() -> EndpointAddr {
        let id = SecretKey::from_bytes(&[7u8; 32]).public();
        EndpointAddr::new(id)
            .with_relay_url("https://relay.example.org".parse().unwrap())
            .with_ip_addr("192.0.2.1:7700".parse().unwrap())
    }

    #[test]
    fn ticket_round_trips() {
        let purposes = [
            TicketPurpose::Server,
            TicketPurpose::Bootstrap,
            TicketPurpose::Device,
            TicketPurpose::Invite,
        ];
        for purpose in purposes {
            for token in [None, Some("abcdefghijklmnopqrstuvwxyz012345".to_string())] {
                let t = LarthecaTicket {
                    addr: addr(),
                    token,
                    purpose,
                };
                let s = t.encode_string();
                assert!(s.starts_with("lartheca"), "{s}");
                let back = LarthecaTicket::decode_string(&s).unwrap();
                assert_eq!(back, t);
            }
        }
    }

    #[test]
    fn rejects_other_ticket_kinds() {
        let t = LarthecaTicket {
            addr: addr(),
            token: None,
            purpose: TicketPurpose::Server,
        };
        let s = t.encode_string();
        let other = format!("endpoint{}", &s["lartheca".len()..]);
        assert!(LarthecaTicket::decode_string(&other).is_err());
    }

    #[test]
    fn validate_token_bounds() {
        assert!(validate_token(&"a".repeat(32)).is_ok());
        assert!(validate_token("aZ09_-aZ09_-aZ09").is_ok());
        assert!(validate_token(&"a".repeat(128)).is_ok());
        assert!(validate_token(&"a".repeat(15)).is_err());
        assert!(validate_token(&"a".repeat(129)).is_err());
        assert!(validate_token(&format!("{} {}", "a".repeat(10), "b".repeat(10))).is_err());
        assert!(validate_token(&format!("{}é", "a".repeat(20))).is_err());
        assert!(validate_token("é").is_err());
    }
}
