//! Development-only transport probe. Reads a ticket from stdin and checks
//! health over iroh without consuming the ticket or printing its token.
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use anyhow::{Context, bail};
use iroh::Endpoint;
use iroh::endpoint::presets;
use iroh_tickets::Ticket;

#[path = "../src/ticket.rs"]
mod ticket;

#[tokio::main]
async fn main() {
    if run().await.is_err() {
        // A transport/parser error may contain sensitive input; do not print it.
        eprintln!(
            "Pairing probe failed: check ticket, server reachability and transport settings."
        );
        std::process::exit(1);
    }
}

async fn run() -> anyhow::Result<()> {
    let mut input = String::new();
    io::stdin().read_line(&mut input)?;
    let ticket = ticket::LarthecaTicket::decode_string(input.trim())
        .map_err(|_| anyhow::anyhow!("invalid ticket"))?;
    match (&ticket.purpose, &ticket.token) {
        (ticket::TicketPurpose::Server, None) => {}
        (ticket::TicketPurpose::Server, Some(_)) | (_, None) => bail!("invalid ticket purpose"),
        (_, Some(token)) => ticket::validate_token(token)?,
    }
    drop(input);
    let mut addr = ticket.addr;
    if let Some(value) = std::env::var_os("LARTHECA_PROBE_DIRECT_ADDR") {
        let direct: SocketAddr = value.to_str().context("invalid direct address")?.parse()?;
        addr = addr.with_ip_addr(direct);
    }
    let endpoint = Endpoint::builder(presets::N0)
        .crypto_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .bind()
        .await?;
    let result = tokio::time::timeout(Duration::from_secs(30), async {
        let conn = endpoint.connect(addr, b"lartheca/1").await?;
        let (mut send, mut recv) = conn.open_bi().await?;
        send.write_all(
            b"GET /api/v1/health HTTP/1.1\r\nHost: lartheca\r\nConnection: close\r\n\r\n",
        )
        .await?;
        send.finish()?;
        let response = recv.read_to_end(64 * 1024).await?;
        let response = std::str::from_utf8(&response)?;
        let status = response.lines().next().context("missing response")?;
        if !status.starts_with("HTTP/1.1 200 ") {
            bail!("health endpoint did not return 200");
        }
        println!("iroh transport connected; health HTTP 200");
        Ok::<(), anyhow::Error>(())
    })
    .await;
    endpoint.close().await;
    result??;
    Ok(())
}
