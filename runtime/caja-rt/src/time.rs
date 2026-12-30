//! Dates, instants and durations, described in section 9 of
//! `docs/runtime/IL.md`. All of them are in UTC.

use std::fmt::{self, Write};

use dashu_int::UBig;

use crate::number::Number;

const SECOND: i128 = 1_000_000_000;
const MINUTE: i128 = 60 * SECOND;
const HOUR: i128 = 60 * MINUTE;
const DAY: i128 = 24 * HOUR;

/// The first and the last day of the years 0 to 9999, counted from 1970.
const FIRST_DAY: i32 = -719_528;
const LAST_DAY: i32 = 2_932_896;
/// 10,000 years: enough for the time between any two instants.
const LONGEST: i128 = (LAST_DAY as i128 - FIRST_DAY as i128 + 1) * DAY;

const DATE_OUT_OF_RANGE: &str = "date out of range";

type Result<T> = std::result::Result<T, String>;

/// A calendar date, as the days since 1970-01-01.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Date(i32);

/// A point in time, as the nanoseconds since 1970-01-01.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Instant(i128);

/// A span of time in nanoseconds.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Duration(i128);

/// The days from 1970-01-01 to a date. The day may be outside of its month.
/// Years are counted from March, so that a leap day comes last.
fn days_since_1970(year: i128, month: i128, day: i128) -> i128 {
    let year = if month <= 2 { year - 1 } else { year };
    let months_since_march = (month + 9) % 12;
    let day_of_year = (153 * months_since_march + 2) / 5 + day - 1;
    let leap_days = year.div_euclid(4) - year.div_euclid(100) + year.div_euclid(400);
    365 * year + leap_days + day_of_year - 719_468
}

impl Date {
    fn from_days(days: i128) -> Result<Date> {
        match i32::try_from(days) {
            Ok(days) if (FIRST_DAY..=LAST_DAY).contains(&days) => Ok(Date(days)),
            _ => Err(DATE_OUT_OF_RANGE.to_string()),
        }
    }

    /// Months and days past the end count on from there. The numbers must have
    /// at most 34 digits.
    pub fn new(year: i128, month: i128, day: i128) -> Result<Date> {
        let months = year * 12 + month - 1;
        let (year, month) = (months.div_euclid(12), months.rem_euclid(12) + 1);
        Date::from_days(days_since_1970(year, month, day))
    }

    /// The date, if there is such a day.
    fn exact(year: i128, month: i128, day: i128) -> Option<Date> {
        let date = Date::new(year, month, day).ok()?;
        (date.parts() == (year as i32, month as i32, day as i32)).then_some(date)
    }

    /// Reads `2026-12-28`.
    pub fn parse(text: &str) -> Option<Date> {
        let bytes = text.as_bytes();
        if bytes.len() != 10 || bytes[4] != b'-' || bytes[7] != b'-' {
            return None;
        }
        let number = |from, to| digits(text.get(from..to)?);
        Date::exact(number(0, 4)?, number(5, 7)?, number(8, 10)?)
    }

    /// The year, the month and the day.
    pub fn parts(self) -> (i32, i32, i32) {
        let days = self.0 + 719_468;
        let era = days.div_euclid(146_097);
        let day_of_era = days.rem_euclid(146_097);
        let year_of_era =
            (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
        let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
        let months_since_march = (5 * day_of_year + 2) / 153;
        let day = day_of_year - (153 * months_since_march + 2) / 5 + 1;
        let month = (months_since_march + 2) % 12 + 1;
        let year = year_of_era + era * 400 + i32::from(month <= 2);
        (year, month, day)
    }

    /// 0 is Sunday.
    pub fn weekday(self) -> i32 {
        (self.0 + 4).rem_euclid(7)
    }

    pub fn add_days(self, days: i128) -> Result<Date> {
        Date::from_days(i128::from(self.0) + days)
    }

    pub fn days_until(self, end: Date) -> i32 {
        end.0 - self.0
    }
}

impl fmt::Display for Date {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let (year, month, day) = self.parts();
        write!(f, "{year:04}-{month:02}-{day:02}")
    }
}

/// A number made of digits only.
fn digits(text: &str) -> Option<i128> {
    let all_digits = !text.is_empty() && text.bytes().all(|b| b.is_ascii_digit());
    all_digits.then(|| text.parse().ok())?
}

impl Instant {
    fn new(nanoseconds: i128) -> Result<Instant> {
        Date::from_days(nanoseconds.div_euclid(DAY))?;
        Ok(Instant(nanoseconds))
    }

    /// From the time since 1970. The numbers must have at most 34 digits.
    pub fn from_unix(seconds: i128, nanoseconds: i128) -> Result<Instant> {
        seconds
            .checked_mul(SECOND)
            .and_then(|seconds| seconds.checked_add(nanoseconds))
            .ok_or_else(|| DATE_OUT_OF_RANGE.to_string())
            .and_then(Instant::new)
    }

    /// Since 1970.
    pub fn nanoseconds(self) -> i128 {
        self.0
    }

    pub fn unix_seconds(self) -> i128 {
        self.0.div_euclid(SECOND)
    }

    pub fn unix_milliseconds(self) -> i128 {
        self.0.div_euclid(SECOND / 1000)
    }

    pub fn date(self) -> Date {
        // `new` made sure that it fits.
        Date(self.0.div_euclid(DAY) as i32)
    }

    fn time(self) -> i128 {
        self.0.rem_euclid(DAY)
    }

    pub fn hour(self) -> i128 {
        self.time() / HOUR
    }

    pub fn minute(self) -> i128 {
        self.time() % HOUR / MINUTE
    }

    pub fn second(self) -> i128 {
        self.time() % MINUTE / SECOND
    }

    pub fn nanosecond(self) -> i128 {
        self.time() % SECOND
    }

    pub fn plus(self, duration: Duration) -> Result<Instant> {
        Instant::new(self.0 + duration.0)
    }

    pub fn since(self, start: Instant) -> Duration {
        Duration(self.0 - start.0)
    }

    pub fn format(self, pattern: &str) -> Result<String> {
        let (year, month, day) = self.date().parts();
        let mut text = String::new();
        for piece in read_pattern(pattern)? {
            match piece {
                Piece::Text(c) => text.push(c),
                Piece::Part(part) => {
                    let value = match part {
                        Part::Year => year.into(),
                        Part::Month => month.into(),
                        Part::Day => day.into(),
                        Part::Hour => self.hour(),
                        Part::Minute => self.minute(),
                        Part::Second => self.second(),
                        Part::Millisecond => self.nanosecond() / 1_000_000,
                    };
                    let _ = write!(text, "{value:0width$}", width = part.length());
                }
            }
        }
        Ok(text)
    }

    /// Fails for an invalid pattern, and gives `None` for a text that doesn't
    /// match it.
    pub fn parse(pattern: &str, text: &str) -> Result<Option<Instant>> {
        Ok(Instant::read(&read_pattern(pattern)?, text))
    }

    fn read(pattern: &[Piece], text: &str) -> Option<Instant> {
        let mut found: [Option<i128>; 7] = [None; 7];
        let mut rest = text;
        for piece in pattern {
            match piece {
                Piece::Text(c) => rest = rest.strip_prefix(*c)?,
                Piece::Part(part) => {
                    let value = digits(rest.get(..part.length())?)?;
                    rest = &rest[part.length()..];
                    if found[*part as usize]
                        .replace(value)
                        .is_some_and(|v| v != value)
                    {
                        return None;
                    }
                }
            }
        }
        if !rest.is_empty() {
            return None;
        }
        let value = |part: Part, missing| found[part as usize].unwrap_or(missing);
        let date = Date::exact(
            value(Part::Year, 0),
            value(Part::Month, 1),
            value(Part::Day, 1),
        )?;
        let (hour, minute) = (value(Part::Hour, 0), value(Part::Minute, 0));
        let second = value(Part::Second, 0);
        if hour > 23 || minute > 59 || second > 59 {
            return None;
        }
        let milliseconds = value(Part::Millisecond, 0) * 1_000_000;
        let time = hour * HOUR + minute * MINUTE + second * SECOND + milliseconds;
        Some(Instant(i128::from(date.0) * DAY + time))
    }

    /// With the character between the date and the time.
    fn write(self, f: &mut impl Write, separator: char) -> fmt::Result {
        let (hour, minute, second) = (self.hour(), self.minute(), self.second());
        let date = self.date();
        write!(f, "{date}{separator}{hour:02}:{minute:02}:{second:02}")?;
        write_fraction(f, self.nanosecond(), 9)
    }

    /// The form of RFC 3339: `2026-12-28T13:40:00Z`.
    pub fn to_rfc3339(self) -> String {
        let mut text = String::new();
        let _ = self.write(&mut text, 'T');
        text.push('Z');
        text
    }

    /// Reads what `to_rfc3339` writes.
    pub fn from_rfc3339(text: &str) -> Option<Instant> {
        let (date, time) = text.strip_suffix('Z')?.split_once('T')?;
        let (time, fraction) = time.split_once('.').unwrap_or((time, "0"));
        if time.len() != 8
            || time
                .bytes()
                .zip(*b"29:59:59")
                .any(|(given, most)| match most {
                    b':' => given != b':',
                    most => given > most,
                })
            || time > "23:59:59"
        {
            return None;
        }
        let mut seconds = i128::from(Date::parse(date)?.0) * 24 * 60 * 60;
        for (part, unit) in time.splitn(3, ':').zip([60 * 60, 60, 1]) {
            seconds += digits(part)? * unit;
        }
        if fraction.len() > 9 {
            return None;
        }
        Instant::from_unix(seconds, digits(&format!("{fraction:0<9}"))?).ok()
    }
}

impl fmt::Display for Instant {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        self.write(f, ' ')
    }
}

/// Writes `.5` for 500 out of 1000, which has 3 digits, and nothing for zero.
fn write_fraction(f: &mut impl Write, value: i128, length: usize) -> fmt::Result {
    if value == 0 {
        return Ok(());
    }
    let text = format!("{value:0length$}");
    write!(f, ".{}", text.trim_end_matches('0'))
}

/// The units a duration can be made of, by the names they have in its text.
const UNITS: [(&str, i128); 8] = [
    ("ns", 1),
    ("us", 1000),
    ("µs", 1000),
    // Another character that looks the same.
    ("μs", 1000),
    ("ms", 1_000_000),
    ("s", SECOND),
    ("m", MINUTE),
    ("h", HOUR),
];

#[derive(Clone, Copy)]
pub enum Unit {
    Millisecond,
    Second,
    Minute,
    Hour,
}

impl Unit {
    fn nanoseconds(self) -> i128 {
        match self {
            Unit::Millisecond => SECOND / 1000,
            Unit::Second => SECOND,
            Unit::Minute => MINUTE,
            Unit::Hour => HOUR,
        }
    }
}

impl Duration {
    pub fn new(nanoseconds: i128) -> Option<Duration> {
        (nanoseconds.abs() <= LONGEST).then_some(Duration(nanoseconds))
    }

    /// Drops what is below a nanosecond.
    pub fn from_units(count: Number, unit: Unit) -> Result<Duration> {
        count
            .times_truncated(unit.nanoseconds() as u64)
            .and_then(Duration::new)
            .ok_or_else(|| "duration out of range".to_string())
    }

    pub fn nanoseconds(self) -> i128 {
        self.0
    }

    pub fn whole_milliseconds(self) -> i128 {
        self.0 / Unit::Millisecond.nanoseconds()
    }

    pub fn in_units(self, unit: Unit) -> Number {
        Number::from(self.0)
            .checked_div(Number::from(unit.nanoseconds()))
            .expect("a unit isn't zero and the result is small")
    }

    /// Reads `1h30m`, `-1.5s` or `0`.
    pub fn parse(text: &str) -> Option<Duration> {
        let (negative, mut rest) = match text.strip_prefix(['-', '+']) {
            Some(rest) => (text.starts_with('-'), rest),
            None => (false, text),
        };
        if rest == "0" {
            return Some(Duration(0));
        }
        if rest.is_empty() {
            return None;
        }
        let mut total = 0;
        while !rest.is_empty() {
            let is_number = |c: char| c.is_ascii_digit() || c == '.';
            let (number, after) = rest.split_at(rest.find(|c| !is_number(c))?);
            let (unit, after) = after.split_at(after.find(is_number).unwrap_or(after.len()));
            let (_, nanoseconds) = UNITS.iter().find(|(name, _)| *name == unit)?;
            let (whole, fraction) = number.split_once('.').unwrap_or((number, ""));
            let digits = format!("{whole}{fraction}");
            if digits.is_empty() || fraction.contains('.') {
                return None;
            }
            let count = UBig::from_str_radix(&digits, 10).ok()?;
            let scale = UBig::from(10u8).pow(fraction.len());
            let part = i128::try_from(count * UBig::from(*nanoseconds as u64) / scale).ok()?;
            total = Duration::new(part.checked_add(total)?)?.0;
            rest = after;
        }
        Some(Duration(if negative { -total } else { total }))
    }
}

impl fmt::Display for Duration {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.0 == 0 {
            return f.write_str("0s");
        }
        if self.0 < 0 {
            f.write_str("-")?;
        }
        let total = self.0.abs();
        if total < SECOND {
            // The largest unit that fits.
            let (unit, size, digits) = match total {
                0..1000 => ("ns", 1, 0),
                1000..1_000_000 => ("µs", 1000, 3),
                _ => ("ms", 1_000_000, 6),
            };
            write!(f, "{}", total / size)?;
            write_fraction(f, total % size, digits)?;
            return f.write_str(unit);
        }
        if total >= HOUR {
            write!(f, "{}h", total / HOUR)?;
        }
        if total >= MINUTE {
            write!(f, "{}m", total % HOUR / MINUTE)?;
        }
        write!(f, "{}", total % MINUTE / SECOND)?;
        write_fraction(f, total % SECOND, 9)?;
        f.write_str("s")
    }
}

#[derive(Clone, Copy)]
enum Part {
    Year,
    Month,
    Day,
    Hour,
    Minute,
    Second,
    Millisecond,
}

impl Part {
    /// How many digits it has.
    fn length(self) -> usize {
        match self {
            Part::Year => 4,
            Part::Millisecond => 3,
            _ => 2,
        }
    }
}

enum Piece {
    Text(char),
    Part(Part),
}

const PARTS: [(&str, Part); 7] = [
    ("YYYY", Part::Year),
    ("MM", Part::Month),
    ("DD", Part::Day),
    ("HH", Part::Hour),
    ("mm", Part::Minute),
    ("ss", Part::Second),
    ("SSS", Part::Millisecond),
];

fn read_pattern(pattern: &str) -> Result<Vec<Piece>> {
    let invalid = || {
        format!("invalid date pattern '{pattern}': describe the date like YYYY-MM-DD HH:mm:ss.SSS")
    };
    let mut pieces = Vec::new();
    let mut rest = pattern;
    while let Some(c) = rest.chars().next() {
        if let Some((name, part)) = PARTS.iter().find(|(name, _)| rest.starts_with(name)) {
            pieces.push(Piece::Part(*part));
            rest = &rest[name.len()..];
        } else if c == '[' {
            let (literal, after) = rest[1..].split_once(']').ok_or_else(invalid)?;
            pieces.extend(literal.chars().map(Piece::Text));
            rest = after;
        } else if c.is_alphanumeric() {
            return Err(invalid());
        } else {
            pieces.push(Piece::Text(c));
            rest = &rest[c.len_utf8()..];
        }
    }
    if !pieces.iter().any(|piece| matches!(piece, Piece::Part(_))) {
        return Err(invalid());
    }
    Ok(pieces)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_instants_back() {
        let first = i128::from(FIRST_DAY) * DAY;
        for nanoseconds in [0, 1, -1, 1_798_564_644_120_000_000, first] {
            let instant = Instant::new(nanoseconds).unwrap();
            assert_eq!(Instant::from_rfc3339(&instant.to_rfc3339()), Some(instant));
        }
        for text in [
            "",
            "2026-12-28",
            "2026-12-28T10:00:00",
            "2026-12-28T10:x:00Z",
            "2026-12-28T24:00:00Z",
            "2026-12-28T10:60:00Z",
            "2026-12-28T1:2:3Z",
        ] {
            assert_eq!(Instant::from_rfc3339(text), None, "{text}");
        }
    }
}
