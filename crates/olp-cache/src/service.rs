use olp_domain::cache::{Controls, Policy};

use crate::remote::{BoxFuture, CacheError};
use crate::store::{Entry, Space, Store, Ticket};

#[derive(Debug, Clone, PartialEq)]
pub struct LookupOutcome {
    pub ticket: Ticket,
    pub entry: Option<Entry>,
    pub similarity: Option<f64>,
}

pub trait CacheService: Send + Sync {
    fn begin<'a>(
        &'a self,
        space: &'a Space,
        encoded: &'a [u8],
    ) -> BoxFuture<'a, Result<Ticket, CacheError>>;

    fn lookup<'a>(
        &'a self,
        space: &'a Space,
        encoded: &'a [u8],
        controls: &'a Controls,
    ) -> BoxFuture<'a, Result<(Ticket, Option<Entry>), CacheError>>;

    fn nearest<'a>(
        &'a self,
        ticket: &'a Ticket,
        vector: &'a [f32],
        policy: &'a Policy,
        controls: &'a Controls,
    ) -> BoxFuture<'a, Result<Option<(Entry, f64)>, CacheError>>;

    fn put<'a>(
        &'a self,
        ticket: &'a Ticket,
        entry: Entry,
        policy: &'a Policy,
        controls: &'a Controls,
        vector: Option<&'a [f32]>,
    ) -> BoxFuture<'a, Result<(), CacheError>>;

    fn purge<'a>(&'a self, kind: &'a str, id: &'a str) -> BoxFuture<'a, Result<(), CacheError>>;
}

impl CacheService for Store {
    fn begin<'a>(
        &'a self,
        space: &'a Space,
        encoded: &'a [u8],
    ) -> BoxFuture<'a, Result<Ticket, CacheError>> {
        Box::pin(async move { Self::begin(self, space, encoded).await })
    }

    fn lookup<'a>(
        &'a self,
        space: &'a Space,
        encoded: &'a [u8],
        controls: &'a Controls,
    ) -> BoxFuture<'a, Result<(Ticket, Option<Entry>), CacheError>> {
        Box::pin(async move { Self::lookup(self, space, encoded, controls).await })
    }

    fn nearest<'a>(
        &'a self,
        ticket: &'a Ticket,
        vector: &'a [f32],
        policy: &'a Policy,
        controls: &'a Controls,
    ) -> BoxFuture<'a, Result<Option<(Entry, f64)>, CacheError>> {
        Box::pin(async move { Self::nearest(self, ticket, vector, policy, controls).await })
    }

    fn put<'a>(
        &'a self,
        ticket: &'a Ticket,
        entry: Entry,
        policy: &'a Policy,
        controls: &'a Controls,
        vector: Option<&'a [f32]>,
    ) -> BoxFuture<'a, Result<(), CacheError>> {
        Box::pin(async move { Self::put(self, ticket, entry, policy, controls, vector).await })
    }

    fn purge<'a>(&'a self, kind: &'a str, id: &'a str) -> BoxFuture<'a, Result<(), CacheError>> {
        Box::pin(async move { Self::purge(self, kind, id).await })
    }
}

pub async fn exact_lookup<S: CacheService + ?Sized>(
    service: &S,
    space: &Space,
    encoded: &[u8],
    controls: &Controls,
) -> Result<LookupOutcome, CacheError> {
    if controls.no_cache {
        let ticket = service.begin(space, encoded).await?;
        return Ok(LookupOutcome {
            ticket,
            entry: None,
            similarity: None,
        });
    }
    let (ticket, entry) = service.lookup(space, encoded, controls).await?;
    Ok(LookupOutcome {
        ticket,
        entry,
        similarity: None,
    })
}
