//! What an array holds. A program goes through one by taking its first item
//! off again and again, so a part of an array is a view of the same memory
//! where that saves copying.

use std::ops::{Deref, Range};
use std::sync::Arc;

use crate::value::{Array, Value};

/// A copy of fewer is as fast as a view.
const FEW: usize = 8;

#[derive(Clone, Debug)]
pub enum Items {
    Own(Vec<Value>),
    /// `all` has items of its own, and more than a view leaves out.
    View {
        all: Arc<Array>,
        range: Range<usize>,
    },
}

impl Items {
    /// The items, to change them.
    pub fn own(&mut self) -> &mut Vec<Value> {
        if let Items::View { .. } = self {
            *self = Items::Own(self.to_vec());
        }
        match self {
            Items::Own(items) => items,
            Items::View { .. } => unreachable!("it has just been replaced"),
        }
    }

    pub fn push(&mut self, item: Value) {
        // This makes a queue fast.
        if let Items::View { all, range } = self
            && let Some(all) = Arc::get_mut(all)
            && range.end == all.items.len()
        {
            all.items.own().push(item);
            range.end += 1;
            return;
        }
        self.own().push(item);
    }

    /// Empties it, giving every value it held.
    pub fn take(&mut self) -> impl Iterator<Item = Value> + use<> {
        let (items, all) = match std::mem::replace(self, Items::Own(Vec::new())) {
            Items::Own(items) => (items, None),
            Items::View { all, .. } => (Vec::new(), Some(Value::Array(all))),
        };
        items.into_iter().chain(all)
    }
}

impl Deref for Items {
    type Target = [Value];

    #[inline]
    fn deref(&self) -> &[Value] {
        match self {
            Items::Own(items) => items,
            Items::View { all, range } => match &all.items {
                Items::Own(items) => &items[range.clone()],
                Items::View { .. } => unreachable!("a view is never of another view"),
            },
        }
    }
}

/// These items of an array. Without all of them, there are none.
pub fn part(array: &mut Arc<Array>, part: Range<usize>) -> Value {
    let Some(items) = array.items.get(part.clone()) else {
        return Value::array(Vec::new());
    };
    let (all, start) = match &array.items {
        Items::Own(items) => (items.len(), 0),
        Items::View { all, range } => (all.items.len(), range.start),
    };
    // A view keeps everything alive, so it must be of a good part of it.
    if part.len() < FEW || part.len() < all / 2 {
        return Value::array(items.to_vec());
    }
    let part = start + part.start..start + part.end;
    if let Some(Array {
        items: Items::View { range, .. },
        ..
    }) = Arc::get_mut(array)
    {
        *range = part;
        return Value::Array(array.clone());
    }
    let all = match &array.items {
        Items::Own(_) => array.clone(),
        Items::View { all, .. } => all.clone(),
    };
    Value::from_items(Items::View { all, range: part })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn numbers(range: Range<usize>) -> Vec<Value> {
        range.map(|n| Value::Number(n.into())).collect()
    }

    fn array(range: Range<usize>) -> Arc<Array> {
        inner(Value::array(numbers(range)))
    }

    fn inner(value: Value) -> Arc<Array> {
        match value {
            Value::Array(array) => array,
            value => panic!("{value} isn't an array"),
        }
    }

    fn is_view(array: &Array) -> bool {
        matches!(array.items, Items::View { .. })
    }

    #[test]
    fn a_part_is_a_view_only_of_a_good_part() {
        let mut all = array(0..100);
        for (range, view) in [(1..100, true), (50..100, true), (10..59, false)] {
            let part = inner(part(&mut all, range.clone()));
            assert_eq!(is_view(&part), view, "{range:?}");
            assert_eq!(*part.items, all.items[range]);
        }
        assert!(!is_view(&inner(part(&mut array(0..8), 1..8))));
        assert!(part(&mut all, 90..101).to_string() == "[]");
        assert!(part(&mut all, 100..100).to_string() == "[]");
    }

    #[test]
    fn a_view_of_a_view_is_of_the_whole_array() {
        let mut all = array(0..100);
        let mut first = inner(part(&mut all, 10..100));
        // Something else has it, so it must stay as it is.
        let _shared = first.clone();
        let second = inner(part(&mut first, 5..80));
        assert_eq!(*first.items, numbers(10..100));
        assert_eq!(*second.items, numbers(15..90));
        match &second.items {
            Items::View { all: base, .. } => assert!(Arc::ptr_eq(base, &all)),
            Items::Own(_) => panic!("it should be a view"),
        }
    }

    #[test]
    fn writing_to_a_view_changes_nothing_else() {
        let mut all = array(0..20);
        let mut tail = inner(part(&mut all, 1..20));
        let other = inner(part(&mut all, 1..20));
        Arc::make_mut(&mut tail).items.push(Value::Nil);
        Arc::make_mut(&mut tail).items.own()[0] = Value::Nil;
        assert_eq!(tail.items.len(), 20);
        assert_eq!(*other.items, numbers(1..20));
        assert_eq!(*all.items, numbers(0..20));
    }

    #[test]
    fn a_queue_stays_short() {
        let mut queue = array(0..20);
        for next in 20..10_000 {
            queue = inner(part(&mut queue, 1..20));
            Arc::make_mut(&mut queue)
                .items
                .push(numbers(next..next + 1).remove(0));
            assert_eq!(*queue.items, numbers(next - 19..next + 1));
            if let Items::View { all, .. } = &queue.items {
                assert!(all.items.len() <= 42);
            }
        }
    }
}
