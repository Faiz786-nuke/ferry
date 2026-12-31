//! Finds the places in Rust code where Ferry can put a small mistake. It reads
//! a file with `[{"path","text"}]` and prints `[{"path","error","places"}]`. A
//! place says which text goes before and after a piece of code; "#" stands for a
//! number. Ferry inserts the texts itself, and drops what the compiler refuses.
//!
//! It also finds SQL that isn't fixed text, and macros that hide code from it.
use std::collections::HashSet;

use proc_macro2::{Delimiter, Spacing, TokenStream, TokenTree};
use serde::{Deserialize, Serialize};
use syn::{
    BinOp, Block, Expr, Lit, Macro, Pat, Stmt, Token,
    parse::Parser,
    punctuated::Punctuated,
    spanned::Spanned,
    visit::{self, Visit},
};

#[derive(Deserialize)]
struct File {
    path: String,
    text: String,
}

#[derive(Serialize)]
struct Found {
    path: String,
    error: Option<String>,
    places: Vec<Place>,
    /// Lines with SQL that is put together from parts.
    sql: Vec<usize>,
    /// Code that this program can't look into.
    hidden: Vec<String>,
}

#[derive(Serialize)]
struct Place {
    from: usize,
    to: usize,
    line: usize,
    before: String,
    after: String,
    what: String,
}

/// Calls that decide something with what a closure answers.
const ASKING: [&str; 13] = [
    "all", "any", "filter", "find", "is_none_or", "is_ok_and", "is_some_and", "partition", "position", "retain", "skip_while", "take_while", "take_if",
];

/// These take SQL.
const QUERIES: [&str; 14] = [
    "batch_execute", "copy_in", "copy_out", "execute", "execute_raw", "execute_typed", "prepare", "prepare_cached", "prepare_typed", "query",
    "query_one", "query_opt", "query_raw", "query_typed",
];

/// These only write logs, or stop the program.
const SILENT: [&str; 16] = [
    "trace", "debug", "info", "warn", "error", "event", "span", "print", "println", "eprint", "eprintln", "dbg", "assert", "assert_eq", "assert_ne",
    "debug_assert",
];

struct Finder<'a> {
    src: &'a str,
    places: Vec<Place>,
    fixed: HashSet<String>,
    sql: Vec<usize>,
    hidden: Vec<String>,
}

/// Collects the names of fixed texts.
struct Fixed(HashSet<String>);

impl<'ast> Visit<'ast> for Fixed {
    fn visit_item_const(&mut self, c: &'ast syn::ItemConst) {
        self.0.insert(c.ident.to_string());
    }
    fn visit_local(&mut self, l: &'ast syn::Local) {
        if let (Pat::Ident(i), Some(init)) = (&l.pat, &l.init)
            && i.mutability.is_none()
            && matches!(&*init.expr, Expr::Lit(_))
        {
            self.0.insert(i.ident.to_string());
        }
        visit::visit_local(self, l);
    }
}

fn is_logic(op: &BinOp) -> bool {
    matches!(op, BinOp::And(_) | BinOp::Or(_))
}

fn strip(e: &Expr) -> &Expr {
    match e {
        Expr::Paren(p) => strip(&p.expr),
        Expr::Group(g) => strip(&g.expr),
        _ => e,
    }
}

/// `let` is allowed only directly in a condition, so nothing can go around it.
fn has_let(e: &Expr) -> bool {
    match e {
        Expr::Let(_) => true,
        Expr::Binary(b) if is_logic(&b.op) => has_let(&b.left) || has_let(&b.right),
        _ => false,
    }
}

fn is_bool(e: &Expr) -> bool {
    match strip(e) {
        Expr::Binary(b) => is_logic(&b.op) || matches!(b.op, BinOp::Eq(_) | BinOp::Ne(_) | BinOp::Lt(_) | BinOp::Le(_) | BinOp::Gt(_) | BinOp::Ge(_)),
        Expr::Unary(u) => matches!(u.op, syn::UnOp::Not(_)),
        Expr::Macro(m) => name(&m.mac) == "matches",
        _ => false,
    }
}

fn name(m: &Macro) -> String {
    m.path.segments.last().map(|s| s.ident.to_string()).unwrap_or_default()
}

fn one_line(s: &str) -> String {
    let s = s.split_whitespace().collect::<Vec<_>>().join(" ");
    if s.chars().count() > 70 { s.chars().take(70).collect::<String>() + "..." } else { s }
}

impl Finder<'_> {
    fn text(&self, n: &impl Spanned) -> &str {
        &self.src[n.span().byte_range()]
    }

    fn wrap(&mut self, n: &impl Spanned, before: &str, after: &str, what: String) {
        let (span, range) = (n.span(), n.span().byte_range());
        self.places.push(Place { from: range.start, to: range.end, line: span.start().line, before: before.into(), after: after.into(), what });
    }

    fn turn(&mut self, e: &Expr) {
        let what = format!("turn the condition around: {}", one_line(self.text(e)));
        self.wrap(e, "(crate::ferryswitch::on(#) != (\n", "))", what);
    }

    /// An `if`, `while` or guard. Its parts are changed one by one if it has any.
    fn condition(&mut self, e: &Expr) {
        if has_let(e) {
            // The first `let` decides whether the branch is taken at all.
            let what = format!("skip the branch: {}", one_line(self.text(e)));
            self.wrap(e, "!crate::ferryswitch::on(#) && ", "", what);
        } else if !matches!(strip(e), Expr::Binary(b) if is_logic(&b.op)) {
            self.turn(e);
        }
        self.inside(e);
    }

    /// Visits a condition without turning it around once more.
    fn inside(&mut self, e: &Expr) {
        match e {
            Expr::Binary(b) if is_logic(&b.op) => self.visit_expr(e),
            Expr::Binary(b) => self.compared(b, e),
            Expr::Macro(m) if name(&m.mac) == "matches" => self.first_argument(&m.mac),
            Expr::Paren(p) => self.inside(&p.expr),
            _ => self.visit_expr(e),
        }
    }

    fn compared(&mut self, b: &syn::ExprBinary, e: &Expr) {
        let (x, y) = (self.text(&b.left).to_owned(), self.text(&b.right).to_owned());
        let whole = one_line(self.text(e));
        match b.op {
            BinOp::Lt(_) | BinOp::Gt(_) => {
                let op = if matches!(b.op, BinOp::Lt(_)) { "<" } else { ">" };
                self.wrap(e, "((", &format!(") || crate::ferryswitch::on(#) && ({x}) == ({y}))"), format!("{op}= in place of {op}: {whole}"));
            }
            BinOp::Le(_) | BinOp::Ge(_) => {
                let op = if matches!(b.op, BinOp::Le(_)) { "<" } else { ">" };
                self.wrap(e, "((", &format!(") && !(crate::ferryswitch::on(#) && ({x}) == ({y})))"), format!("{op} in place of {op}=: {whole}"));
            }
            _ => {}
        }
        visit::visit_expr_binary(self, b);
    }

    fn first_argument(&mut self, m: &Macro) {
        // matches!(value, pattern): only the value is an expression.
        let first: TokenStream = m.tokens.clone().into_iter().take_while(|t| !matches!(t, TokenTree::Punct(p) if p.as_char() == ',')).collect();
        if let Ok(e) = syn::parse2::<Expr>(first) {
            self.visit_expr(&e);
        }
    }

    fn arguments(&mut self, tokens: &TokenStream, skip: usize) {
        if let Ok(l) = Punctuated::<Expr, Token![,]>::parse_terminated.parse2(tokens.clone()) {
            for e in l.iter().skip(skip) {
                self.visit_expr(e);
            }
        }
    }

    /// The inside of json!, which isn't Rust: objects have texts as keys.
    fn json(&mut self, tokens: TokenStream) {
        let list: Vec<TokenTree> = tokens.into_iter().collect();
        if let [TokenTree::Group(g)] = &list[..]
            && matches!(g.delimiter(), Delimiter::Brace | Delimiter::Bracket)
        {
            let inside: Vec<TokenTree> = g.stream().into_iter().collect();
            for part in inside.split(|t| matches!(t, TokenTree::Punct(p) if p.as_char() == ',')) {
                let mut value = part;
                if g.delimiter() == Delimiter::Brace {
                    let mut joint = false;
                    let colon = part.iter().position(|t| {
                        let TokenTree::Punct(p) = t else {
                            joint = false;
                            return false;
                        };
                        let single = p.as_char() == ':' && p.spacing() == Spacing::Alone && !joint;
                        joint = p.spacing() == Spacing::Joint;
                        single
                    });
                    let Some(at) = colon else { continue };
                    if let Ok(e) = syn::parse2::<Expr>(part[..at].iter().cloned().collect()) {
                        self.visit_expr(&e);
                    }
                    value = &part[at + 1..];
                }
                self.json(value.iter().cloned().collect());
            }
            return;
        }
        if let Ok(e) = syn::parse2::<Expr>(list.into_iter().collect()) {
            self.visit_expr(&e);
        }
    }

    fn mac(&mut self, m: &Macro, whole: Option<&Expr>) {
        match name(m).as_str() {
            "format" => {
                if let Some(e) = whole {
                    let what = format!("another text than {}", one_line(self.text(e)));
                    self.wrap(e, "crate::ferryswitch::string(#, ", ")", what);
                }
                self.arguments(&m.tokens, 1);
            }
            "write" | "writeln" => self.arguments(&m.tokens, 2),
            "vec" => self.arguments(&m.tokens, 0),
            "json" => self.json(m.tokens.clone()),
            "matches" => {
                if let Some(e) = whole {
                    self.turn(e);
                }
                self.first_argument(m);
            }
            "concat" | "env" | "option_env" | "stringify" | "line" | "file" | "select" | "join" | "try_join" | "unreachable" => {}
            n if SILENT.contains(&n) => {}
            n => self.hidden.push(format!("line {}: {n}!", m.path.span().start().line)),
        }
    }

    fn check_sql(&mut self, name: &str, sql: Option<&Expr>) {
        let Some(sql) = sql.filter(|_| QUERIES.contains(&name)) else { return };
        let fixed = match sql {
            Expr::Lit(_) => true,
            Expr::Path(p) => p.path.segments.last().is_some_and(|s| self.fixed.contains(&s.ident.to_string())),
            Expr::Macro(m) => crate::name(&m.mac) == "concat",
            _ => false,
        };
        if !fixed {
            self.sql.push(sql.span().start().line);
        }
    }

    fn statements(&mut self, b: &Block) {
        for (i, s) in b.stmts.iter().enumerate() {
            let left_out = match s {
                Stmt::Macro(m) => matches!(name(&m.mac).as_str(), "write" | "writeln"),
                Stmt::Expr(e, semi) => {
                    let e = if let Expr::Try(t) = e { &*t.expr } else { e };
                    let e = if let Expr::Await(a) = e { &*a.base } else { e };
                    let works = match e {
                        Expr::Call(_) | Expr::MethodCall(_) | Expr::Assign(_) => true,
                        Expr::Binary(_) => true, // such as +=
                        Expr::Macro(m) => matches!(name(&m.mac).as_str(), "write" | "writeln"),
                        Expr::Return(r) => r.expr.is_none(),
                        Expr::Break(b) => b.expr.is_none() && b.label.is_none(),
                        Expr::Continue(c) => c.label.is_none(),
                        _ => false,
                    };
                    works && (semi.is_some() || i + 1 < b.stmts.len())
                }
                _ => false,
            };
            if left_out {
                let what = format!("leave out: {}", one_line(self.text(s)));
                self.wrap(s, "if !crate::ferryswitch::on(#) {\n", " }", what);
            }
        }
    }
}

impl<'ast> Visit<'ast> for Finder<'_> {
    // Constants, types, patterns and attributes can't call a function.
    fn visit_item_const(&mut self, _: &'ast syn::ItemConst) {}
    fn visit_impl_item_const(&mut self, _: &'ast syn::ImplItemConst) {}
    fn visit_expr_const(&mut self, _: &'ast syn::ExprConst) {}
    fn visit_expr_repeat(&mut self, _: &'ast syn::ExprRepeat) {}
    fn visit_item_enum(&mut self, _: &'ast syn::ItemEnum) {}
    fn visit_item_struct(&mut self, _: &'ast syn::ItemStruct) {}
    fn visit_type(&mut self, _: &'ast syn::Type) {}
    fn visit_pat(&mut self, _: &'ast Pat) {}
    fn visit_attribute(&mut self, _: &'ast syn::Attribute) {}
    fn visit_generic_argument(&mut self, _: &'ast syn::GenericArgument) {}

    fn visit_item_static(&mut self, s: &'ast syn::ItemStatic) {
        // LazyLock::new(|| ...): only the closure runs later.
        struct Closures<'a, 'b>(&'a mut Finder<'b>);
        impl<'ast> Visit<'ast> for Closures<'_, '_> {
            fn visit_expr_closure(&mut self, c: &'ast syn::ExprClosure) {
                self.0.visit_expr(&c.body);
            }
        }
        Closures(self).visit_expr(&s.expr);
    }

    fn visit_item_mod(&mut self, m: &'ast syn::ItemMod) {
        let test = m.attrs.iter().any(|a| a.path().is_ident("cfg") && self.text(a).contains("test"));
        if !test {
            visit::visit_item_mod(self, m);
        }
    }

    fn visit_item_fn(&mut self, f: &'ast syn::ItemFn) {
        if f.sig.constness.is_none() {
            visit::visit_item_fn(self, f);
        }
    }

    fn visit_block(&mut self, b: &'ast Block) {
        self.statements(b);
        visit::visit_block(self, b);
    }

    fn visit_expr_method_call(&mut self, c: &'ast syn::ExprMethodCall) {
        let name = c.method.to_string();
        self.check_sql(&name, c.args.first());
        self.visit_expr(&c.receiver);
        for a in &c.args {
            match a {
                Expr::Closure(f) if ASKING.contains(&name.as_str()) && !matches!(&*f.body, Expr::Block(_) | Expr::Async(_)) => self.condition(&f.body),
                a => self.visit_expr(a),
            }
        }
    }

    fn visit_expr_call(&mut self, c: &'ast syn::ExprCall) {
        if let Expr::Path(p) = &*c.func
            && let Some(s) = p.path.segments.last()
        {
            self.check_sql(&s.ident.to_string(), c.args.iter().nth(1)); // after the client
        }
        visit::visit_expr_call(self, c);
    }

    fn visit_item_macro(&mut self, m: &'ast syn::ItemMacro) {
        self.hidden.push(format!("line {}: {}!", m.span().start().line, name(&m.mac)));
    }

    fn visit_stmt_macro(&mut self, m: &'ast syn::StmtMacro) {
        self.mac(&m.mac, None);
    }

    fn visit_expr_macro(&mut self, m: &'ast syn::ExprMacro) {
        self.mac(&m.mac, Some(&Expr::Macro(m.clone())));
    }

    fn visit_expr_if(&mut self, i: &'ast syn::ExprIf) {
        self.condition(&i.cond);
        self.visit_block(&i.then_branch);
        if let Some((_, e)) = &i.else_branch {
            self.visit_expr(e);
        }
    }

    fn visit_expr_while(&mut self, w: &'ast syn::ExprWhile) {
        self.condition(&w.cond);
        self.visit_block(&w.body);
    }

    fn visit_expr_match(&mut self, m: &'ast syn::ExprMatch) {
        self.visit_expr(&m.expr);
        // Without an arm, a later one that takes everything answers.
        // None and constants look like names too, but start with a capital letter.
        let rest = m.arms.last().is_some_and(|a| match &a.pat {
            Pat::Wild(_) => true,
            Pat::Ident(i) => i.subpat.is_none() && i.ident.to_string().starts_with(char::is_lowercase),
            _ => false,
        });
        for (i, a) in m.arms.iter().enumerate() {
            if let Pat::Guard(g) = &a.pat {
                self.condition(&g.guard);
            } else if rest && i + 1 < m.arms.len() {
                let what = format!("leave out the case: {}", one_line(self.text(&a.pat)));
                self.wrap(&a.pat, "", " if !crate::ferryswitch::on(#)", what);
            }
            self.visit_expr(&a.body);
        }
    }

    fn visit_expr_binary(&mut self, b: &'ast syn::ExprBinary) {
        let e = Expr::Binary(b.clone());
        if is_logic(&b.op) {
            let and = matches!(b.op, BinOp::And(_));
            for part in [&*b.left, &*b.right] {
                let same = matches!(part, Expr::Binary(i) if is_logic(&i.op) && matches!(i.op, BinOp::And(_)) == and);
                if !same && !has_let(part) {
                    let what = format!("leave out the condition: {}", one_line(self.text(part)));
                    self.wrap(part, if and { "(crate::ferryswitch::on(#) || (\n" } else { "(!crate::ferryswitch::on(#) && (\n" }, "))", what);
                }
                if !matches!(part, Expr::Let(_)) {
                    self.inside(part);
                } else {
                    self.visit_expr(part);
                }
            }
            return;
        }
        if is_bool(&e) && matches!(b.op, BinOp::Eq(_) | BinOp::Ne(_)) {
            self.turn(&e);
        }
        self.compared(b, &e);
    }

    fn visit_expr_lit(&mut self, l: &'ast syn::ExprLit) {
        match &l.lit {
            Lit::Int(_) => self.wrap(&l.lit, "crate::ferryswitch::int(#, ", ")", format!("one more than {}", self.text(&l.lit))),
            Lit::Str(_) => self.wrap(&l.lit, "crate::ferryswitch::text(#, ", ")", format!("another text than {}", one_line(self.text(&l.lit)))),
            _ => {}
        }
    }
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let input = std::fs::read_to_string(std::env::args().nth(1).ok_or("name a file")?)?;
    let files: Vec<File> = serde_json::from_str(&input)?;
    let mut out = Vec::new();
    for f in files {
        let mut finder = Finder { src: &f.text, places: Vec::new(), fixed: HashSet::new(), sql: Vec::new(), hidden: Vec::new() };
        let error = match syn::parse_file(&f.text) {
            Ok(tree) => {
                let mut fixed = Fixed(HashSet::new());
                fixed.visit_file(&tree);
                finder.fixed = fixed.0;
                finder.visit_file(&tree);
                None
            }
            Err(e) => Some(format!("{}:{}: {e}", f.path, e.span().start().line)),
        };
        out.push(Found { path: f.path, error, places: finder.places, sql: finder.sql, hidden: finder.hidden });
    }
    serde_json::to_writer(std::io::stdout(), &out)?;
    Ok(())
}
