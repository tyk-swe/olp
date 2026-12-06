use std::collections::HashMap;
use std::time::Duration;

use futures_util::StreamExt;
use redis::Value;
use redis::aio::PubSub;

use super::client::Client;
use super::error::CommandError;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StreamEntry {
    pub id: String,
    pub fields: HashMap<String, Vec<u8>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PubSubMessage {
    pub channel: String,
    pub payload: Vec<u8>,
}

pub struct PubSubSubscription {
    inner: PubSub,
}

impl PubSubSubscription {
    pub async fn subscribe(client: &Client, channels: &[&str]) -> Result<Self, CommandError> {
        let mut pubsub =
            tokio::time::timeout(client.timeout(), client.raw_client().get_async_pubsub())
                .await
                .map_err(|_| CommandError::timeout())?
                .map_err(CommandError::from_redis)?;
        for channel in channels {
            tokio::time::timeout(client.timeout(), pubsub.subscribe(*channel))
                .await
                .map_err(|_| CommandError::timeout())?
                .map_err(CommandError::from_redis)?;
        }
        Ok(Self { inner: pubsub })
    }

    pub async fn next_message(&mut self) -> Option<PubSubMessage> {
        let mut stream = self.inner.on_message();
        let msg = stream.next().await?;
        Some(PubSubMessage {
            channel: msg.get_channel_name().to_owned(),
            payload: msg.get_payload_bytes().to_vec(),
        })
    }
}

pub async fn xadd(
    client: &Client,
    stream: &str,
    fields: &[(&str, &[u8])],
) -> Result<String, CommandError> {
    let mut cmd = redis::cmd("XADD");
    cmd.arg(stream).arg("*");
    for &(field, value) in fields {
        cmd.arg(field).arg(value);
    }
    client.execute(&cmd).await
}

pub async fn xgroup_create_mkstream(
    client: &Client,
    stream: &str,
    group: &str,
    start_id: &str,
) -> Result<(), CommandError> {
    let mut cmd = redis::cmd("XGROUP");
    cmd.arg("CREATE")
        .arg(stream)
        .arg(group)
        .arg(start_id)
        .arg("MKSTREAM");
    let _: Value = client.execute(&cmd).await?;
    Ok(())
}

#[derive(Debug, Clone, Copy)]
pub struct StreamReadOptions<'a> {
    pub group: &'a str,
    pub consumer: &'a str,
    pub stream: &'a str,
    pub id: &'a str,
    pub count: usize,
    pub block: Duration,
    pub caller_timeout: Option<Duration>,
}

pub async fn xreadgroup_blocking(
    client: &Client,
    options: StreamReadOptions<'_>,
) -> Result<Vec<StreamEntry>, CommandError> {
    let count_str = options.count.to_string();
    let block_ms = options.block.as_millis().to_string();
    let reply = client
        .do_blocking(
            &[
                "XREADGROUP",
                "GROUP",
                options.group,
                options.consumer,
                "COUNT",
                &count_str,
                "BLOCK",
                &block_ms,
                "STREAMS",
                options.stream,
                options.id,
            ],
            options.caller_timeout,
        )
        .await?;
    Ok(parse_xread_entries(&reply))
}

pub async fn xack(
    client: &Client,
    stream: &str,
    group: &str,
    ids: &[&str],
) -> Result<u64, CommandError> {
    if ids.is_empty() {
        return Ok(0);
    }
    let mut cmd = redis::cmd("XACK");
    cmd.arg(stream).arg(group);
    for id in ids {
        cmd.arg(*id);
    }
    client.execute(&cmd).await
}

pub async fn publish(client: &Client, channel: &str, payload: &[u8]) -> Result<u64, CommandError> {
    let mut cmd = redis::cmd("PUBLISH");
    cmd.arg(channel).arg(payload);
    client.execute(&cmd).await
}

pub fn parse_xread_entries(value: &Value) -> Vec<StreamEntry> {
    let mut entries = Vec::new();
    match value {
        Value::Array(streams) => {
            for stream in streams {
                if let Value::Array(pair) = stream
                    && pair.len() == 2
                    && let Value::Array(records) = &pair[1]
                {
                    collect_records(records, &mut entries);
                }
            }
        }
        Value::Map(streams) => {
            for (_, records_val) in streams {
                if let Value::Array(records) = records_val {
                    collect_records(records, &mut entries);
                }
            }
        }
        _ => {}
    }
    entries
}

fn collect_records(records: &[Value], out: &mut Vec<StreamEntry>) {
    for record in records {
        let Value::Array(pair) = record else {
            continue;
        };
        if pair.len() != 2 {
            continue;
        }
        let id = match &pair[0] {
            Value::BulkString(b) => String::from_utf8_lossy(b).into_owned(),
            Value::SimpleString(s) => s.clone(),
            _ => continue,
        };
        let mut fields = HashMap::new();
        if let Value::Array(kvs) = &pair[1] {
            for [k_val, v_val] in kvs.as_chunks::<2>().0 {
                let key = match k_val {
                    Value::BulkString(b) => String::from_utf8_lossy(b).into_owned(),
                    Value::SimpleString(s) => s.clone(),
                    _ => continue,
                };
                let val = match v_val {
                    Value::BulkString(b) => b.clone(),
                    Value::SimpleString(s) => s.as_bytes().to_vec(),
                    _ => Vec::new(),
                };
                fields.insert(key, val);
            }
        }
        out.push(StreamEntry { id, fields });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_xread_entries_handles_resp2_and_nil() {
        assert_eq!(parse_xread_entries(&Value::Nil), Vec::<StreamEntry>::new());
        let reply = Value::Array(vec![Value::Array(vec![
            Value::BulkString(b"olp:inst:events".to_vec()),
            Value::Array(vec![Value::Array(vec![
                Value::BulkString(b"1700000000000-0".to_vec()),
                Value::Array(vec![
                    Value::BulkString(b"payload".to_vec()),
                    Value::BulkString(b"{\"ok\":true}".to_vec()),
                ]),
            ])]),
        ])]);
        let entries = parse_xread_entries(&reply);
        assert_eq!(entries.len(), 1);
        assert_eq!(entries[0].id, "1700000000000-0");
        assert_eq!(
            entries[0].fields.get("payload").map(Vec::as_slice),
            Some(b"{\"ok\":true}".as_slice())
        );
    }
}
