//! Strict RFC 3339 UTC timestamp parsing (no external date library).

/// Parses an RFC 3339 UTC timestamp such as `2026-11-28T14:02:11Z` into Unix seconds.
///
/// Accepted form: `YYYY-MM-DDTHH:MM:SS`, an optional fraction of 1 to 9 digits (truncated to
/// whole seconds), then `Z` or `+00:00`. Years 1970 to 9999. Returns `None` for anything else,
/// including impossible dates such as February 30.
pub fn parse_rfc3339_utc(text: &str) -> Option<i64> {
    let b = text.as_bytes();
    if b.len() < 20 {
        return None;
    }
    let separators = [(4, b'-'), (7, b'-'), (10, b'T'), (13, b':'), (16, b':')];
    if separators.iter().any(|&(i, c)| b[i] != c) {
        return None;
    }
    let year = number(&b[0..4])?;
    let month = number(&b[5..7])?;
    let day = number(&b[8..10])?;
    let hour = number(&b[11..13])?;
    let minute = number(&b[14..16])?;
    let second = number(&b[17..19])?;

    let mut rest = &b[19..];
    if let Some(after_dot) = rest.strip_prefix(b".") {
        let digits = after_dot.iter().take_while(|c| c.is_ascii_digit()).count();
        if digits == 0 || digits > 9 {
            return None;
        }
        rest = &after_dot[digits..];
    }
    if rest != b"Z" && rest != b"+00:00" {
        return None;
    }

    if !(1970..=9999).contains(&year)
        || !(1..=12).contains(&month)
        || day < 1
        || day > days_in_month(year, month)
        || hour > 23
        || minute > 59
        || second > 59
    {
        return None;
    }
    Some(days_from_civil(year, month, day) * 86_400 + hour * 3_600 + minute * 60 + second)
}

fn number(digits: &[u8]) -> Option<i64> {
    if digits.is_empty() || !digits.iter().all(u8::is_ascii_digit) {
        return None;
    }
    Some(
        digits
            .iter()
            .fold(0_i64, |acc, d| acc * 10 + i64::from(d - b'0')),
    )
}

fn is_leap_year(year: i64) -> bool {
    (year % 4 == 0 && year % 100 != 0) || year % 400 == 0
}

fn days_in_month(year: i64, month: i64) -> i64 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if is_leap_year(year) => 29,
        2 => 28,
        _ => 0,
    }
}

/// Days since 1970-01-01 for a proleptic Gregorian date (Howard Hinnant's algorithm), valid
/// for the non-negative years accepted above.
fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    let y = if month <= 2 { year - 1 } else { year };
    let era = y / 400;
    let year_of_era = y - era * 400;
    let month_from_march = (month + 9) % 12;
    let day_of_year = (153 * month_from_march + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    era * 146_097 + day_of_era - 719_468
}

#[cfg(test)]
mod tests {
    use super::parse_rfc3339_utc;

    #[test]
    fn parses_known_instants() {
        assert_eq!(parse_rfc3339_utc("1970-01-01T00:00:00Z"), Some(0));
        assert_eq!(parse_rfc3339_utc("2000-02-29T12:00:00Z"), Some(951_825_600));
        assert_eq!(
            parse_rfc3339_utc("2026-11-28T14:02:11Z"),
            Some(1_795_874_531)
        );
        assert_eq!(
            parse_rfc3339_utc("2026-11-28T14:02:11.250Z"),
            Some(1_795_874_531)
        );
        assert_eq!(
            parse_rfc3339_utc("2026-11-28T14:02:11+00:00"),
            Some(1_795_874_531)
        );
    }

    #[test]
    fn rejects_malformed_or_impossible_values() {
        for bad in [
            "",
            "2026-11-28",
            "2026-11-28 14:02:11Z",
            "2026-11-28T14:02:11",
            "2026-11-28T14:02:11+01:00",
            "2026-11-28T14:02:11.Z",
            "2026-11-28T14:02:11.1234567890Z",
            "2026-02-30T00:00:00Z",
            "2025-02-29T00:00:00Z",
            "2026-13-01T00:00:00Z",
            "2026-11-28T24:00:00Z",
            "2026-11-28T14:60:00Z",
            "2026-11-28T14:02:60Z",
            "1969-12-31T23:59:59Z",
            "+026-11-28T14:02:11Z",
            "2026-11-28T14:02:11Zjunk",
        ] {
            assert_eq!(parse_rfc3339_utc(bad), None, "{bad:?} should be rejected");
        }
    }
}
