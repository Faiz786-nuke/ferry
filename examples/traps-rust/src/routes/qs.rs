//! Reads queries and forms like the qs package, version 6.16, with the settings
//! of Express 4: a=1&a=2, a[]=1, a[2]=x, a[b][c]=1. One thing is simpler: a list
//! index at or over the limit makes an object, but adding more values to such an
//! object isn't repeated in every detail.
use std::collections::BTreeMap;

use serde_json::{Map, Value};

use super::web::Fail;
use crate::{db::Error, js};

#[derive(Clone, Copy)]
pub struct Options {
    pub depth: usize,
    pub array_limit: usize,
    /// Whether deeper names are an error.
    pub strict: bool,
}

/// For the query of an address.
pub const QUERY: Options = Options { depth: 5, array_limit: 1000, strict: false };

enum Node {
    Text(String),
    List(List),
    Object(Object),
}

/// A list can have holes, like an array in JavaScript.
#[derive(Default)]
struct List {
    at: BTreeMap<usize, Node>,
    length: usize,
    /// The last index that was added because of a conflict.
    conflict: Option<usize>,
}

#[derive(Default)]
struct Object {
    at: Vec<(String, Node)>,
    conflict: Option<usize>,
}

impl List {
    fn set(&mut self, i: usize, v: Node) {
        self.at.insert(i, v);
        self.length = self.length.max(i + 1);
    }

    fn push(&mut self, v: Node) {
        self.set(self.length, v);
    }

    /// Adds a value, or all values of a list with its holes.
    fn concat(mut self, v: Node) -> Self {
        let Node::List(l) = v else {
            self.push(v);
            return self;
        };
        let from = self.length;
        self.at.extend(l.at.into_iter().map(|(i, e)| (from + i, e)));
        self.length = from + l.length;
        self
    }
}

impl Object {
    fn take(&mut self, k: &str) -> Option<(usize, Node)> {
        let i = self.at.iter().position(|(n, _)| n == k)?;
        let old = self.at.get_mut(i)?;
        Some((i, std::mem::replace(&mut old.1, Node::Text(String::new()))))
    }

    /// Adds a value, or merges it with the one that is there.
    fn add(&mut self, k: String, v: Node) {
        let number = as_index(&k);
        match self.take(&k) {
            Some((i, old)) => self.at[i].1 = merge(old, v),
            None => self.at.push((k, v)),
        }
        if let (Some(c), Some(n)) = (self.conflict, number) {
            self.conflict = Some(c.max(n));
        }
    }
}

fn as_index(s: &str) -> Option<usize> {
    s.parse::<usize>().ok().filter(|n| n.to_string() == s)
}

pub fn parse(s: &str, o: Options) -> Result<Map<String, Value>, Fail> {
    let mut values = Object::default();
    for raw in s.split('&').take(1000) {
        let part = raw.replace("%5B", "[").replace("%5b", "[").replace("%5D", "]").replace("%5d", "]");
        let mut at = part.find('=');
        if let (Some(b), Some(first)) = (part.find("]="), at)
            && (part[..first].contains('[') || raw.contains("]="))
        {
            at = Some(b + 1);
        }
        let (key, value) = at.map_or((part.as_str(), ""), |at| (&part[..at], &part[at + 1..]));
        let (key, value) = (decode(key), Node::Text(decode(value)));
        match values.take(&key) {
            None => values.at.push((key, value)),
            Some((i, Node::List(mut l))) => {
                l.push(value);
                values.at[i].1 = Node::List(l);
            }
            Some((i, old)) => values.at[i].1 = Node::List(List::default().concat(old).concat(value)),
        }
    }
    let mut out = Node::Object(Object::default());
    for (k, v) in values.at {
        let segments = split(&k, o)?;
        if !segments.is_empty() {
            out = merge(out, nest(&segments, v, o));
        }
    }
    match plain(out) {
        Value::Object(m) => Ok(m),
        _ => Ok(Map::new()),
    }
}

fn decode(s: &str) -> String {
    let s = s.replace('+', " ");
    js::decode(&s).unwrap_or(s)
}

/// Turns a[b][c] into a, [b] and [c].
fn split(key: &str, o: Options) -> Result<Vec<String>, Fail> {
    let Some(mut open) = key.find('[') else {
        return Ok(if key.is_empty() { Vec::new() } else { vec![key.into()] });
    };
    let mut out = Vec::new();
    if open > 0 {
        out.push(key[..open].to_owned());
    }
    for _ in 0..o.depth {
        let mut level = 0;
        let end = key[open..].bytes().position(|b| {
            match b {
                b'[' => level += 1,
                b']' => level -= 1,
                _ => {}
            }
            level == 0
        });
        let Some(end) = end.map(|e| open + e + 1) else {
            out.push(format!("[{}]", &key[open..]));
            return Ok(out);
        };
        out.push(key[open..end].to_owned());
        let Some(next) = key[end..].find('[') else {
            return Ok(out);
        };
        open = end + next;
    }
    if o.strict {
        return Err(Fail::Internal(Error::Other("the query is too deep".into())));
    }
    out.push(format!("[{}]", &key[open..]));
    Ok(out)
}

fn nest(segments: &[String], leaf: Node, o: Options) -> Node {
    segments.iter().rev().fold(leaf, |leaf, s| {
        if s == "[]" {
            return Node::List(List::default().concat(leaf));
        }
        let inside = s.strip_prefix('[').and_then(|s| s.strip_suffix(']'));
        if let Some(i) = inside.and_then(as_index).filter(|i| *i < o.array_limit) {
            let mut l = List::default();
            l.set(i, leaf);
            return Node::List(l);
        }
        let mut object = Object::default();
        let name = inside.unwrap_or(s);
        if name != "__proto__" {
            object.at.push((name.to_owned(), leaf));
        }
        Node::Object(object)
    })
}

/// Puts `source` into `target`.
fn merge(target: Node, source: Node) -> Node {
    match (target, source) {
        (Node::List(mut l), s @ Node::Text(_)) => {
            l.push(s);
            Node::List(l)
        }
        (Node::Object(mut o), s @ Node::Text(_)) => {
            if let Some(c) = o.conflict {
                o.conflict = Some(c + 1);
                o.at.push(((c + 1).to_string(), s));
                return Node::Object(o);
            }
            let mut l = List::default().concat(Node::Object(o)).concat(s);
            l.conflict = Some(1);
            Node::List(l)
        }
        (t @ Node::Text(_), s) => {
            let object = matches!(s, Node::Object(_));
            let mut l = List::default().concat(t).concat(s);
            if object {
                l.conflict = Some(l.length - 1);
            }
            Node::List(l)
        }
        (Node::List(mut into), Node::List(from)) => {
            for (i, v) in from.at {
                match into.at.remove(&i) {
                    None => into.set(i, v),
                    Some(old) if !matches!(old, Node::Text(_)) && !matches!(v, Node::Text(_)) => into.set(i, merge(old, v)),
                    Some(old) => {
                        into.set(i, old);
                        into.push(v);
                    }
                }
            }
            Node::List(into)
        }
        (Node::List(into), Node::Object(from)) => {
            let conflict = into.conflict.map(|_| into.length - 1);
            let at = into.at.into_iter().map(|(i, v)| (i.to_string(), v)).collect();
            merge(Node::Object(Object { at, conflict }), Node::Object(from))
        }
        (Node::Object(mut into), Node::List(from)) => {
            for (i, v) in from.at {
                into.add(i.to_string(), v);
            }
            Node::Object(into)
        }
        (Node::Object(mut into), Node::Object(from)) => {
            for (k, v) in from.at {
                into.add(k, v);
            }
            Node::Object(into)
        }
    }
}

/// Removes the holes.
fn plain(n: Node) -> Value {
    match n {
        Node::Text(s) => s.into(),
        Node::List(l) => l.at.into_values().map(plain).collect(),
        Node::Object(o) => o.at.into_iter().map(|(k, v)| (k, plain(v))).collect::<Map<_, _>>().into(),
    }
}
