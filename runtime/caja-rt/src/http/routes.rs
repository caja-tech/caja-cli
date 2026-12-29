//! Finds the route for a request. The most specific one that matches wins, so
//! the order in which a program adds its routes makes no difference.

use super::decode;

/// Names and values from a path.
type Parameters = Vec<(String, String)>;

#[derive(Debug, PartialEq, Eq)]
enum Segment {
    Text(String),
    /// `:name`, for exactly one segment.
    Parameter(String),
}

#[derive(Debug)]
pub struct Pattern {
    text: String,
    segments: Vec<Segment>,
    /// Whether it also matches everything below, after a slash.
    is_open: bool,
    /// The name for what is below, from `:name*`.
    rest: Option<String>,
}

/// How the paths that one pattern matches relate to those of another.
#[derive(Debug, PartialEq, Eq)]
enum Relation {
    None,
    Same,
    /// The first one matches some of the paths of the second, and no others.
    Narrower,
    Wider,
    /// Each matches a path that the other doesn't, and one that it does.
    Overlap,
}

impl Pattern {
    pub fn text(&self) -> &str {
        &self.text
    }

    pub fn parse(text: &str) -> Result<Pattern, String> {
        let invalid = |reason: &str| Err(format!("invalid path '{text}': {reason}"));
        let Some(path) = text.strip_prefix('/') else {
            return invalid("it has to start with '/'");
        };
        let mut pattern = Pattern {
            text: text.to_string(),
            segments: Vec::new(),
            is_open: false,
            rest: None,
        };
        let mut names = Vec::new();
        let mut parts = path.split('/').peekable();
        while let Some(part) = parts.next() {
            let is_last = parts.peek().is_none();
            if part.is_empty() {
                if !is_last {
                    return invalid("it has an empty part");
                }
                pattern.is_open = true;
                continue;
            }
            if part.contains(['{', '}']) {
                return invalid("write a parameter like ':name'");
            }
            let Some(name) = part.strip_prefix(':').filter(|name| !name.is_empty()) else {
                pattern.segments.push(Segment::Text(part.to_string()));
                continue;
            };
            let name = match name.strip_suffix('*').filter(|name| !name.is_empty()) {
                Some(_) if !is_last => return invalid("nothing can come after a '*'"),
                Some(name) => {
                    pattern.is_open = true;
                    pattern.rest = Some(name.to_string());
                    name
                }
                None => {
                    pattern.segments.push(Segment::Parameter(name.to_string()));
                    name
                }
            };
            if names.contains(&name) {
                return invalid(&format!("it has two parameters named '{name}'"));
            }
            names.push(name);
        }
        Ok(pattern)
    }

    /// The parameters for a path, if it matches.
    fn matches(&self, path: &[String]) -> Option<Parameters> {
        let is_long_enough = if self.is_open {
            path.len() > self.segments.len()
        } else {
            path.len() == self.segments.len()
        };
        if !is_long_enough {
            return None;
        }
        let mut parameters = Vec::new();
        for (segment, part) in self.segments.iter().zip(path) {
            match segment {
                Segment::Text(text) if text == part => {}
                Segment::Parameter(name) if !part.is_empty() => {
                    parameters.push((name.clone(), part.clone()));
                }
                _ => return None,
            }
        }
        if let Some(name) = &self.rest {
            parameters.push((name.clone(), path[self.segments.len()..].join("/")));
        }
        Some(parameters)
    }

    fn relation(&self, other: &Pattern) -> Relation {
        let (mut is_narrower, mut is_wider) = (false, false);
        for (a, b) in self.segments.iter().zip(&other.segments) {
            match (a, b) {
                (Segment::Text(a), Segment::Text(b)) if a != b => return Relation::None,
                (Segment::Text(_), Segment::Parameter(_)) => is_narrower = true,
                (Segment::Parameter(_), Segment::Text(_)) => is_wider = true,
                _ => {}
            }
        }
        let (length, other_length) = (self.segments.len(), other.segments.len());
        if length < other_length && self.is_open {
            is_wider = true;
        } else if length > other_length && other.is_open {
            is_narrower = true;
        } else if length != other_length || self.is_open != other.is_open {
            return Relation::None;
        }
        match (is_narrower, is_wider) {
            (false, false) => Relation::Same,
            (true, false) => Relation::Narrower,
            (false, true) => Relation::Wider,
            (true, true) => Relation::Overlap,
        }
    }
}

#[derive(Debug)]
pub struct Route {
    pub method: String,
    pub pattern: Pattern,
}

/// A folder whose files are served.
#[derive(Debug)]
pub struct Folder {
    /// Always an open one.
    pub prefix: Pattern,
    pub path: String,
}

/// What a server has to offer.
#[derive(Debug, Default)]
pub struct Routes {
    pub routes: Vec<Route>,
    pub folders: Vec<Folder>,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Found<'a> {
    /// The route's position, and the parameters of the path.
    Route(usize, Parameters),
    /// The folder's path, and where in it to look.
    File(&'a str, Vec<String>),
    /// There is something for this path with a slash at its end.
    WithSlash,
    /// It only exists for these methods.
    OtherMethod(Vec<String>),
    Nothing,
}

impl Routes {
    pub fn add(&mut self, method: &str, path: &str) -> Result<(), String> {
        let pattern = Pattern::parse(path)?;
        for route in self.routes.iter().filter(|route| route.method == method) {
            let other = &route.pattern.text;
            match route.pattern.relation(&pattern) {
                Relation::Same => {
                    return Err(format!(
                        "there are two routes for the same paths: {method} {other} and {method} {path}"
                    ));
                }
                Relation::Overlap => {
                    return Err(format!(
                        "some paths match both {method} {other} and {method} {path}, and neither is more specific"
                    ));
                }
                _ => {}
            }
        }
        self.routes.push(Route {
            method: method.to_string(),
            pattern,
        });
        Ok(())
    }

    pub fn add_folder(&mut self, prefix: &str, path: &str) -> Result<(), String> {
        let slash = if prefix.ends_with('/') { "" } else { "/" };
        let prefix = Pattern::parse(&format!("{prefix}{slash}"))?;
        if prefix
            .segments
            .iter()
            .any(|s| matches!(s, Segment::Parameter(_)))
        {
            return Err(format!(
                "the path '{}' of a folder can't have parameters",
                prefix.text
            ));
        }
        if (self.folders.iter()).any(|f| f.prefix.relation(&prefix) == Relation::Same) {
            return Err(format!("there are two folders for {}", prefix.text));
        }
        self.folders.push(Folder {
            prefix,
            path: path.to_string(),
        });
        Ok(())
    }

    /// Finds what to do for a path, which is still encoded. `None` if it isn't
    /// encoded right.
    pub fn find(&self, method: &str, path: &str) -> Option<Found<'_>> {
        let parts = path.strip_prefix('/')?.split('/');
        let mut parts = parts
            .map(|part| decode(part, false))
            .collect::<Option<Vec<_>>>()?;
        match self.find_parts(method, &parts) {
            Found::Nothing if parts.last().is_some_and(|part| !part.is_empty()) => {
                parts.push(String::new());
                match self.find_parts(method, &parts) {
                    Found::Nothing => Some(Found::Nothing),
                    _ => Some(Found::WithSlash),
                }
            }
            found => Some(found),
        }
    }

    fn find_parts(&self, method: &str, path: &[String]) -> Found<'_> {
        // A route for GET also answers HEAD, which only asks for the headers.
        let wanted = if method == "HEAD" { "GET" } else { method };
        let mut methods: Vec<&str> = Vec::new();
        let mut best: Option<(usize, &Pattern, Parameters)> = None;
        for (index, route) in self.routes.iter().enumerate() {
            let Some(parameters) = route.pattern.matches(path) else {
                continue;
            };
            methods.push(&route.method);
            let is_better = |(_, other, _): &(usize, &Pattern, _)| {
                route.pattern.relation(other) == Relation::Narrower
            };
            if route.method == wanted && best.as_ref().is_none_or(is_better) {
                best = Some((index, &route.pattern, parameters));
            }
        }
        let folders = self
            .folders
            .iter()
            .filter(|f| f.prefix.matches(path).is_some());
        let folder = folders.max_by_key(|folder| folder.prefix.segments.len());
        if let Some(folder) = folder {
            methods.push("GET");
            // Where both match the same paths, the route is the one that counts.
            let is_better = |(_, pattern, _): &(usize, &Pattern, _)| {
                folder.prefix.relation(pattern) == Relation::Narrower
            };
            if wanted == "GET" && best.as_ref().is_none_or(is_better) {
                let inside = path[folder.prefix.segments.len()..].to_vec();
                return Found::File(&folder.path, inside);
            }
        }
        if let Some((index, _, parameters)) = best {
            return Found::Route(index, parameters);
        }
        if methods.is_empty() {
            return Found::Nothing;
        }
        if methods.contains(&"GET") {
            methods.push("HEAD");
        }
        methods.sort_unstable();
        methods.dedup();
        Found::OtherMethod(methods.into_iter().map(str::to_string).collect())
    }
}

/// Resolves `.`, `..` and empty parts of a path that starts with a slash.
pub fn clean(path: &str) -> String {
    let mut parts: Vec<&str> = Vec::new();
    for part in path.split('/') {
        match part {
            "" | "." => {}
            ".." => {
                parts.pop();
            }
            part => parts.push(part),
        }
    }
    let ends_open = matches!(path.rsplit('/').next(), Some("" | "." | ".."));
    let slash = if ends_open && !parts.is_empty() {
        "/"
    } else {
        ""
    };
    format!("/{}{slash}", parts.join("/"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn routes(texts: &[&str]) -> Routes {
        let mut routes = Routes::default();
        for text in texts {
            let (method, path) = text.split_once(' ').unwrap();
            match method {
                "FOLDER" => routes.add_folder(path, path).unwrap(),
                _ => routes.add(method, path).unwrap(),
            }
        }
        routes
    }

    /// The route or folder for a path and its parameters.
    fn find(texts: &[&str], method: &str, path: &str) -> String {
        match routes(texts).find(method, path) {
            Some(Found::Route(index, parameters)) => {
                // Folders have their own positions.
                let texts: Vec<_> = texts.iter().filter(|t| !t.starts_with("FOLDER")).collect();
                let parameters = parameters.iter().map(|(n, v)| format!(" {n}={v}"));
                format!("{}{}", texts[index], parameters.collect::<String>())
            }
            Some(Found::File(folder, path)) => format!("FOLDER {folder} {}", path.join("|")),
            other => format!("{other:?}"),
        }
    }

    #[test]
    fn the_most_specific_route_wins() {
        let mut texts = [
            "GET /",
            "GET /files/exact",
            "GET /files/:path*",
            "GET /users/:id",
            "GET /users/me",
            "GET /users/:id/posts/:post",
        ];
        for _ in 0..2 {
            for (path, want) in [
                ("/", "GET /"),
                ("/other/thing", "GET /"),
                ("/files/exact", "GET /files/exact"),
                ("/files/a/b%2Fc/d", "GET /files/:path* path=a/b/c/d"),
                ("/files/", "GET /files/:path* path="),
                ("/users/me", "GET /users/me"),
                ("/users/7%20a", "GET /users/:id id=7 a"),
                ("/users/", "GET /"),
                ("/users/7/posts/8", "GET /users/:id/posts/:post id=7 post=8"),
            ] {
                assert_eq!(find(&texts, "GET", path), want, "{path}");
            }
            texts.reverse();
        }
    }

    #[test]
    fn says_what_is_missing() {
        let texts = ["GET /a", "POST /a", "PUT /b", "GET /c/", "FOLDER /static"];
        for (method, path, want) in [
            ("HEAD", "/a", "GET /a"),
            (
                "DELETE",
                "/a",
                r#"Some(OtherMethod(["GET", "HEAD", "POST"]))"#,
            ),
            ("GET", "/b", r#"Some(OtherMethod(["PUT"]))"#),
            ("GET", "/x", "Some(Nothing)"),
            ("GET", "/a/", "Some(Nothing)"),
            ("GET", "/c", "Some(WithSlash)"),
            ("GET", "/static", "Some(WithSlash)"),
            ("GET", "/static/", "FOLDER /static "),
            ("GET", "/static/a/b.css", "FOLDER /static a|b.css"),
            ("POST", "/static/a", r#"Some(OtherMethod(["GET", "HEAD"]))"#),
            ("GET", "/%zz", "None"),
        ] {
            assert_eq!(find(&texts, method, path), want, "{method} {path}");
        }
    }

    #[test]
    fn routes_and_folders_live_together() {
        let texts = [
            "GET /:all*",
            "FOLDER /static/",
            "GET /static/api",
            "FOLDER /static/deep",
        ];
        assert_eq!(find(&texts, "GET", "/static/a"), "FOLDER /static/ a");
        assert_eq!(find(&texts, "GET", "/static/api"), "GET /static/api");
        assert_eq!(
            find(&texts, "GET", "/static/deep/x"),
            "FOLDER /static/deep x"
        );
        assert_eq!(find(&texts, "GET", "/x"), "GET /:all* all=x");
        assert_eq!(find(&["GET /s/", "FOLDER /s"], "GET", "/s/x"), "GET /s/");
    }

    #[test]
    fn rejects_paths_that_clash() {
        for (first, second, want) in [
            ("/a", "/a", "the same paths"),
            ("/a/:x", "/a/:y", "the same paths"),
            ("/a/", "/a/:rest*", "the same paths"),
            ("/a/:x", "/:y/b", "neither is more specific"),
            ("/:x/b/", "/a/:y/c", "neither is more specific"),
        ] {
            let mut routes = routes(&[&format!("GET {first}")]);
            let error = routes.add("GET", second).unwrap_err();
            assert!(error.contains(want), "{first} {second}: {error}");
            routes.add("POST", second).unwrap();
        }
        for path in ["a", "", "/a//b", "/:x/:x", "/:x*/b", "/{x}"] {
            let error = Pattern::parse(path).unwrap_err();
            assert!(error.starts_with("invalid path"), "{error}");
        }
        assert!(Routes::default().add_folder("/:x", ".").is_err());
        assert!(routes(&["FOLDER /a"]).add_folder("/a/", ".").is_err());
    }

    #[test]
    fn cleans_paths() {
        for (path, want) in [
            ("/", "/"),
            ("/a/b", "/a/b"),
            ("/a/b/", "/a/b/"),
            ("//a///b", "/a/b"),
            ("/a/./b/../c", "/a/c"),
            ("/a/b/..", "/a/"),
            ("/../..", "/"),
            ("/a..b/.c", "/a..b/.c"),
        ] {
            assert_eq!(clean(path), want, "{path}");
        }
    }
}
