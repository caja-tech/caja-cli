//! Limits how many requests of the same kind a server handles. A program gives
//! each request a key that says what kind it is.

use std::borrow::Cow;
use std::cell::RefCell;
use std::collections::HashMap;
use std::sync::mpsc::Sender;
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::Instant;

use super::Event;
use super::redis::{Count, Redis};
use crate::number::Number;

const SECOND: u128 = 1_000_000_000;

/// How many keys there are before the first search for those that can go.
const FIRST_SWEEP: usize = 1024;

#[derive(Debug)]
pub enum Limiter {
    Rate(Rate),
    Concurrency(Concurrency),
    Shared(Shared),
}

/// A bucket for each key, with a token for each request. New ones arrive at a
/// steady rate until it is full.
#[derive(Debug)]
pub struct Rate {
    burst: u128,
    /// The nanoseconds until the next token.
    period: u128,
    start: Instant,
    buckets: Mutex<Buckets>,
}

#[derive(Debug)]
struct Buckets {
    /// When each bucket will be full again, in nanoseconds since the start. A
    /// key without one has a full bucket.
    full_at: HashMap<Box<str>, u128>,
    /// The number of buckets at which to drop the full ones.
    sweep_at: usize,
}

#[derive(Debug)]
pub struct Concurrency {
    most: u64,
    /// How many are running for each key, without those that have none.
    running: Mutex<HashMap<Box<str>, u64>>,
}

/// Counts in Redis, which several servers can share.
#[derive(Debug)]
pub struct Shared {
    most: i64,
    /// In seconds.
    window: i64,
    redis: Redis,
}

/// What a limiter says about a request.
#[derive(Clone, Debug, Default)]
pub struct Decision {
    /// The text for the client, if the request is refused.
    pub refusal: Option<Cow<'static, str>>,
    /// For the response, whatever the decision.
    pub headers: Vec<(Cow<'static, str>, String)>,
}

/// A request that went through a limiter.
#[derive(Debug)]
pub struct Pass {
    pub decision: Decision,
    /// What it holds while it runs.
    place: RefCell<Option<Place>>,
}

/// One of the requests that may run at the same time, until it is dropped.
/// That also happens when the request fails.
#[derive(Debug)]
struct Place {
    limiter: Arc<Limiter>,
    key: Box<str>,
}

/// All that is done with a lock is complete or changes nothing, so a panic
/// can't leave anything half done.
fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

fn whole(number: Number, what: &str) -> Result<u32, String> {
    let index = number.to_index().filter(|index| *index > 0);
    index
        .and_then(|index| u32::try_from(index).ok())
        .ok_or_else(|| format!("invalid {what} {number}: it has to be a whole number from 1"))
}

impl Limiter {
    pub fn rate(per_second: Number, burst: Number) -> Result<Arc<Limiter>, String> {
        let burst = whole(burst, "burst")?.into();
        let period = Number::from(SECOND as i128)
            .checked_div(per_second)
            .ok()
            .and_then(|period| u64::try_from(period.ceil().to_integer()?).ok())
            .filter(|period| *period > 0)
            .ok_or_else(|| format!("invalid rate {per_second}: it has to be more than 0"))?;
        Ok(Arc::new(Limiter::Rate(Rate {
            burst,
            period: period.into(),
            start: Instant::now(),
            buckets: Mutex::new(Buckets {
                full_at: HashMap::new(),
                sweep_at: FIRST_SWEEP,
            }),
        })))
    }

    pub fn concurrency(most: Number) -> Result<Arc<Limiter>, String> {
        Ok(Arc::new(Limiter::Concurrency(Concurrency {
            most: whole(most, "limit")?.into(),
            running: Mutex::default(),
        })))
    }

    pub fn shared(most: Number, window: Number) -> Result<Arc<Limiter>, String> {
        Ok(Arc::new(Limiter::Shared(Shared {
            most: whole(most, "limit")?.into(),
            window: whole(window, "window")?.into(),
            redis: Redis::from_environment(),
        })))
    }

    /// Decides about a request. If that takes a look at Redis, the decision
    /// arrives later, as an event with this number.
    pub fn admit(
        self: &Arc<Limiter>,
        key: &str,
        number: u64,
        events: Sender<Event>,
    ) -> Option<Pass> {
        match &**self {
            Limiter::Rate(rate) => {
                let now = rate.start.elapsed().as_nanos();
                Some(rate.admit(key, now).into())
            }
            Limiter::Concurrency(limit) => {
                let decision = limit.admit(key);
                let place = decision.refusal.is_none().then(|| Place {
                    limiter: self.clone(),
                    key: key.into(),
                });
                Some(Pass {
                    decision,
                    place: RefCell::new(place),
                })
            }
            Limiter::Shared(shared) => {
                shared.ask(key, number, events);
                None
            }
        }
    }
}

impl From<Decision> for Pass {
    fn from(decision: Decision) -> Pass {
        Pass {
            decision,
            place: RefCell::default(),
        }
    }
}

impl Pass {
    /// Makes room for another request.
    pub fn finish(&self) {
        self.place.take();
    }
}

impl Drop for Place {
    fn drop(&mut self) {
        if let Limiter::Concurrency(limit) = &*self.limiter {
            limit.release(&self.key);
        }
    }
}

/// The headers of both limiters that count requests over time.
fn rate_decision(limit: u128, left: u128, reset: u128, retry: Option<u128>) -> Decision {
    let mut headers = vec![
        ("X-RateLimit-Limit".into(), limit.to_string()),
        ("X-RateLimit-Remaining".into(), left.to_string()),
        ("X-RateLimit-Reset".into(), reset.to_string()),
    ];
    if let Some(retry) = retry {
        // With 0, a client would try again at once.
        headers.push(("Retry-After".into(), retry.max(1).to_string()));
    }
    Decision {
        refusal: retry.map(|_| "too many requests".into()),
        headers,
    }
}

impl Rate {
    fn admit(&self, key: &str, now: u128) -> Decision {
        let mut buckets = lock(&self.buckets);
        let Buckets { full_at, sweep_at } = &mut *buckets;
        if full_at.len() >= *sweep_at {
            full_at.retain(|_, full_at| *full_at > now);
            *sweep_at = FIRST_SWEEP.max(full_at.len() * 2);
        }
        let until_full = full_at.get(key).map_or(0, |at| at.saturating_sub(now));
        let capacity = self.burst * self.period;
        let after = until_full + self.period;
        if after > capacity {
            let retry = (after - capacity).div_ceil(SECOND);
            return rate_decision(self.burst, 0, until_full.div_ceil(SECOND), Some(retry));
        }
        full_at.insert(key.into(), now + after);
        let left = (capacity - after) / self.period;
        rate_decision(self.burst, left, after.div_ceil(SECOND), None)
    }
}

impl Concurrency {
    fn admit(&self, key: &str) -> Decision {
        let mut running = lock(&self.running);
        let count = running.get(key).copied().unwrap_or(0);
        let is_full = count >= self.most;
        if !is_full {
            running.insert(key.into(), count + 1);
        }
        let left = self.most.saturating_sub(count + 1);
        Decision {
            refusal: is_full.then_some("too many concurrent requests".into()),
            headers: vec![
                ("X-Concurrency-Limit".into(), self.most.to_string()),
                ("X-Concurrency-Remaining".into(), left.to_string()),
            ],
        }
    }

    fn release(&self, key: &str) {
        let mut running = lock(&self.running);
        match running.get_mut(key) {
            Some(count) if *count > 1 => *count -= 1,
            _ => drop(running.remove(key)),
        }
    }
}

impl Shared {
    fn ask(&self, key: &str, number: u64, events: Sender<Event>) {
        let (most, window) = (self.most, self.window);
        // Limiters with other numbers have counts of their own.
        let name = format!("caja:ratelimit:{most}:{window}:{key}");
        self.redis.count(name, window, move |count| {
            // A server that can't reach Redis still works, without a limit.
            let decision = count.map_or_else(Decision::default, |count| judge(count, most, window));
            // Nobody is there any more if the program has ended.
            let _ = events.send(Event::Decision { number, decision });
        });
    }
}

fn judge(
    Count {
        count,
        seconds_left,
    }: Count,
    most: i64,
    window: i64,
) -> Decision {
    // It is negative for a counter that never ends.
    let reset = if seconds_left < 0 {
        window
    } else {
        seconds_left
    } as u128;
    let left = most.saturating_sub(count).max(0) as u128;
    let retry = (count > most).then_some(reset);
    rate_decision(most as u128, left, reset, retry)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn number(text: &str) -> Number {
        Number::parse(text).unwrap()
    }

    fn rate(per_second: &str, burst: &str) -> Result<Arc<Limiter>, String> {
        Limiter::rate(number(per_second), number(burst))
    }

    /// The headers' values, without their names.
    fn values(decision: &Decision) -> String {
        let values: Vec<_> = decision.headers.iter().map(|(_, v)| v.as_str()).collect();
        values.join(" ")
    }

    #[test]
    fn a_bucket_fills_up_again() {
        let limiter = rate("0.5", "2").unwrap();
        let Limiter::Rate(rate) = &*limiter else {
            unreachable!()
        };
        let at = |key: &str, milliseconds: u128| {
            let decision = rate.admit(key, milliseconds * 1_000_000);
            values(&decision)
        };
        // Limit, remaining, reset, and when to try again.
        assert_eq!(at("a", 0), "2 1 2");
        assert_eq!(at("a", 0), "2 0 4");
        assert_eq!(at("a", 0), "2 0 4 2");
        assert_eq!(at("b", 0), "2 1 2");
        assert_eq!(at("a", 1999), "2 0 3 1");
        assert_eq!(at("a", 2000), "2 0 4");
        // It never holds more than two.
        assert_eq!(at("a", 100_000), "2 1 2");
        assert_eq!(at("a", 100_000), "2 0 4");
        assert_eq!(at("a", 100_000), "2 0 4 2");
    }

    #[test]
    fn full_buckets_are_dropped() {
        let limiter = rate("1000", "1").unwrap();
        let Limiter::Rate(rate) = &*limiter else {
            unreachable!()
        };
        for index in 0..10_000u128 {
            // Each bucket is full again after 1 ms, or 10 other requests.
            rate.admit(&index.to_string(), index * 100_000);
        }
        assert!(lock(&rate.buckets).full_at.len() <= FIRST_SWEEP);
    }

    #[test]
    fn requests_make_room_when_they_end() {
        let limiter = Limiter::concurrency(number("2")).unwrap();
        let (events, _) = std::sync::mpsc::channel();
        let admit = |key: &str| limiter.admit(key, 0, events.clone()).unwrap();
        let first = admit("a");
        let second = admit("a");
        assert_eq!(values(&first.decision), "2 1");
        assert_eq!(values(&second.decision), "2 0");
        assert!(admit("a").decision.refusal.is_some());
        assert!(admit("b").decision.refusal.is_none());
        first.finish();
        // Dropping it doesn't make room twice.
        drop(first);
        let third = admit("a");
        assert!(third.decision.refusal.is_none());
        assert!(admit("a").decision.refusal.is_some());
        drop((second, third));
        let Limiter::Concurrency(limit) = &*limiter else {
            unreachable!()
        };
        assert!(lock(&limit.running).is_empty());
    }

    /// Runs something on 8 threads at the same time, 1000 times on each.
    fn on_threads(limiter: &Arc<Limiter>, run: impl Fn(&Arc<Limiter>) + Sync) {
        std::thread::scope(|scope| {
            for _ in 0..8 {
                scope.spawn(|| (0..1000).for_each(|_| run(limiter)));
            }
        });
    }

    #[test]
    fn threads_count_together() {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let (events, _) = std::sync::mpsc::channel();
        // A token takes much longer to arrive than this test.
        let allowed = AtomicUsize::new(0);
        on_threads(&rate("0.0001", "777").unwrap(), |limiter| {
            let pass = limiter.admit("a", 0, events.clone()).unwrap();
            if pass.decision.refusal.is_none() {
                allowed.fetch_add(1, Ordering::SeqCst);
            }
        });
        assert_eq!(allowed.into_inner(), 777);

        let limiter = Limiter::concurrency(number("3")).unwrap();
        let running = AtomicUsize::new(0);
        on_threads(&limiter, |limiter| {
            let pass = limiter.admit("a", 0, events.clone()).unwrap();
            if pass.decision.refusal.is_none() {
                assert!(running.fetch_add(1, Ordering::SeqCst) < 3);
                std::thread::yield_now();
                running.fetch_sub(1, Ordering::SeqCst);
            }
        });
        let Limiter::Concurrency(limit) = &*limiter else {
            unreachable!()
        };
        assert!(lock(&limit.running).is_empty());
    }

    #[test]
    fn judges_a_shared_count() {
        let judged = |count, seconds_left| {
            let decision = judge(
                Count {
                    count,
                    seconds_left,
                },
                3,
                60,
            );
            (decision.refusal.is_some(), values(&decision))
        };
        assert_eq!(judged(1, 60), (false, "3 2 60".to_string()));
        assert_eq!(judged(3, 9), (false, "3 0 9".to_string()));
        assert_eq!(judged(4, 9), (true, "3 0 9 9".to_string()));
        assert_eq!(judged(4, 0), (true, "3 0 0 1".to_string()));
        assert_eq!(judged(4, -1), (true, "3 0 60 60".to_string()));
    }

    #[test]
    fn checks_its_numbers() {
        for (per_second, burst) in [("0", "1"), ("-1", "1"), ("1", "0"), ("1", "1.5")] {
            assert!(rate(per_second, burst).is_err(), "{per_second}, {burst}");
        }
        assert!(rate("1e30", "4294967295").is_ok());
        assert!(rate("1e-30", "1").is_err());
        assert!(Limiter::concurrency(number("0.5")).is_err());
        assert!(Limiter::shared(number("1"), number("-1")).is_err());
    }
}
