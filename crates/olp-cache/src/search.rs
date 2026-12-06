use std::cmp::Ordering;
use std::error::Error as _;

use olp_domain::cache::{Controls, Policy};
use olp_platform::coordination::{CommandError, SearchDocument};
use redis::Value;

use crate::remote::{CacheError, CmdArg};
use crate::store::{Entry, Store, Ticket, reply_string};
use crate::vector::{encode_vector_le, similarity_from_cosine_distance};

struct Candidate {
    key: String,
    score: f64,
    sealed: Option<String>,
}

impl Store {
    pub(crate) async fn ensure_index(&self, dimension: usize) -> Result<String, CacheError> {
        let name = format!("{}vectors:{dimension}", self.prefix());
        {
            let guard = self
                .known_vector_indexes
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.contains(&name) {
                return Ok(name);
            }
        }
        self.create_index(dimension).await
    }

    async fn create_index(&self, dimension: usize) -> Result<String, CacheError> {
        let name = format!("{}vectors:{dimension}", self.prefix());
        let entry_prefix = format!("{}entry:", self.prefix());
        let dim = dimension.to_string();
        let create_args = [
            CmdArg::from("FT.CREATE"),
            CmdArg::from(name.as_str()),
            CmdArg::from("ON"),
            CmdArg::from("HASH"),
            CmdArg::from("PREFIX"),
            CmdArg::from("1"),
            CmdArg::from(entry_prefix),
            CmdArg::from("SCHEMA"),
            CmdArg::from("bucket"),
            CmdArg::from("TAG"),
            CmdArg::from("vector"),
            CmdArg::from("VECTOR"),
            CmdArg::from("HNSW"),
            CmdArg::from("6"),
            CmdArg::from("TYPE"),
            CmdArg::from("FLOAT32"),
            CmdArg::from("DIM"),
            CmdArg::from(dim),
            CmdArg::from("DISTANCE_METRIC"),
            CmdArg::from("COSINE"),
        ];
        if self.client.execute_args(&create_args).await.is_err() {
            let info_args = [CmdArg::from("FT.INFO"), CmdArg::from(name.as_str())];
            if self.client.execute_args(&info_args).await.is_err() {
                return Err(CacheError::Unavailable);
            }
        }
        self.known_vector_indexes
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .insert(name.clone());
        Ok(name)
    }

    async fn generations_current(&self, ticket: &Ticket) -> Result<bool, CacheError> {
        if ticket.generation_keys.is_empty()
            || ticket.generation_keys.len() != ticket.generation_values.len()
        {
            return Ok(false);
        }
        let mut args = Vec::with_capacity(1 + ticket.generation_keys.len());
        args.push(CmdArg::from("MGET"));
        for key in &ticket.generation_keys {
            args.push(CmdArg::from(key.as_str()));
        }
        let value = self
            .client
            .execute_args(&args)
            .await
            .map_err(|_| CacheError::Unavailable)?;
        let Value::Array(list) = value else {
            return Err(CacheError::Unavailable);
        };
        if list.len() != ticket.generation_keys.len() {
            return Err(CacheError::Unavailable);
        }
        for (item, expected) in list.iter().zip(&ticket.generation_values) {
            let current = reply_string(item)?;
            if current != *expected {
                return Ok(false);
            }
        }
        Ok(true)
    }

    pub async fn nearest(
        &self,
        ticket: &Ticket,
        vector: &[f32],
        policy: &Policy,
        controls: &Controls,
    ) -> Result<Option<(Entry, f64)>, CacheError> {
        if !self.generations_current(ticket).await? {
            return Ok(None);
        }
        let effective = policy.effective();
        let name = self.ensure_index(vector.len()).await?;
        let query = format!(
            "(@bucket:{{{}}})=>[KNN {} @vector $v]",
            self.vector_bucket(ticket),
            effective.max_candidates
        );
        let limit = effective.max_candidates.to_string();
        let mut search_args = vec![
            CmdArg::from(name.as_str()),
            CmdArg::from(query),
            CmdArg::from("PARAMS"),
            CmdArg::from("2"),
            CmdArg::from("v"),
            CmdArg::Bytes(encode_vector_le(vector)),
            CmdArg::from("RETURN"),
            CmdArg::from("2"),
            CmdArg::from("__vector_score"),
            CmdArg::from("sealed"),
            CmdArg::from("LIMIT"),
            CmdArg::from("0"),
            CmdArg::from(limit),
            CmdArg::from("DIALECT"),
            CmdArg::from("2"),
        ];
        let documents = match self.client.search_args(&search_args).await {
            Ok(docs) => docs,
            Err(err) if is_missing_index(&err) => {
                self.known_vector_indexes
                    .write()
                    .unwrap_or_else(std::sync::PoisonError::into_inner)
                    .remove(&name);
                let recreated = self.create_index(vector.len()).await?;
                search_args[0] = CmdArg::from(recreated);
                self.client
                    .search_args(&search_args)
                    .await
                    .map_err(|_| CacheError::Unavailable)?
            }
            Err(_) => return Err(CacheError::Unavailable),
        };
        let candidates = self.search_candidates(&documents, &effective)?;
        for candidate in candidates {
            let candidate_ticket = Ticket {
                key: candidate.key,
                bucket: ticket.bucket.clone(),
                vector_space: ticket.vector_space.clone(),
                generation_keys: Vec::new(),
                generation_values: Vec::new(),
            };
            let entry = match candidate.sealed {
                Some(raw) => self.open(&candidate_ticket, &raw, controls)?,
                None => self.get_entry(&candidate_ticket, controls).await?,
            };
            if let Some(entry) = entry {
                return Ok(Some((entry, candidate.score)));
            }
        }
        Ok(None)
    }

    fn search_candidates(
        &self,
        documents: &[SearchDocument],
        policy: &Policy,
    ) -> Result<Vec<Candidate>, CacheError> {
        let prefix = format!("{}entry:", self.prefix());
        let mut candidates = Vec::with_capacity(documents.len());
        for doc in documents {
            if !doc.key.starts_with(&prefix) {
                return Err(CacheError::Unavailable);
            }
            let raw_distance = doc
                .fields
                .get("__vector_score")
                .ok_or(CacheError::Unavailable)?;
            let distance: f64 = raw_distance.parse().map_err(|_| CacheError::Unavailable)?;
            if !distance.is_finite() {
                return Err(CacheError::Unavailable);
            }
            let similarity = similarity_from_cosine_distance(distance);
            if similarity >= policy.similarity_threshold && similarity <= 1.000_001 {
                candidates.push(Candidate {
                    key: doc.key.clone(),
                    score: similarity.min(1.0),
                    sealed: doc.fields.get("sealed").cloned(),
                });
            }
        }
        candidates.sort_by(|a, b| {
            b.score
                .partial_cmp(&a.score)
                .unwrap_or(Ordering::Equal)
                .then_with(|| a.key.cmp(&b.key))
        });
        Ok(candidates)
    }
}

pub(crate) fn is_missing_index(err: &CommandError) -> bool {
    if err.is_ambiguous() {
        return false;
    }
    let Some(cause) = err.source() else {
        return false;
    };
    let msg = cause.to_string().to_ascii_lowercase();
    msg.contains("no such index")
        || msg.contains("index not found")
        || msg.contains("unknown index")
        || (msg.contains("index with name '") && msg.contains("' not found in database "))
}
