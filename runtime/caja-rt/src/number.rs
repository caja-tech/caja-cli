//! `Number`: a finite decimal with 34 significant digits, rounding half to even.
//! See section 5 of `docs/runtime/IL.md`.

use std::cmp::Ordering;
use std::fmt;

use std::ops::Neg;

use dashu_float::round::mode::HalfEven;
use dashu_float::{Context, Repr};
use dashu_int::ops::SquareRootRem;
use dashu_int::{IBig, UBig};

/// Significant digits kept.
const DIGITS: u32 = 34;
const COEFFICIENT_LIMIT: u128 = 10u128.pow(DIGITS);
/// Largest and smallest power of ten of a number's first digit.
const MAX_MAGNITUDE: i32 = 6144;
const MIN_MAGNITUDE: i32 = -6143;
/// Magnitudes printed without an exponent.
const PLAIN_MAGNITUDES: std::ops::Range<i32> = -10..34;

/// The value is `±coefficient × 10^exponent`.
///
/// The form is canonical, so equal numbers have equal fields: the exponent is
/// as close to zero as 34 digits allow, and zero is `0 × 10^0`, not negative.
/// In particular every whole number below 10^34 has exponent 0, which keeps
/// integer arithmetic free of rescaling.
#[derive(Clone, Copy, PartialEq, Eq, Hash)]
pub struct Number {
    coefficient: u128,
    exponent: i16,
    negative: bool,
}

/// Why an operation has no result.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum NumberError {
    DivisionByZero,
    TooLarge,
    Undefined,
}

impl fmt::Display for NumberError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            NumberError::DivisionByZero => "division by zero",
            NumberError::TooLarge => "number too large",
            NumberError::Undefined => "result is undefined",
        })
    }
}

type Result<T> = std::result::Result<T, NumberError>;

fn digit_count(value: u128) -> u32 {
    value.checked_ilog10().map_or(0, |log| log + 1)
}

/// `value × 10^power`, if it fits.
fn scale_up(value: u128, power: i32) -> Option<u128> {
    let power = u32::try_from(power).ok()?;
    value.checked_mul(10u128.checked_pow(power)?)
}

/// Whether the last digit is 0. Dividing 128 bits is slow, so this adds two
/// remainders instead: 2^64 is one more than a multiple of 5.
fn ends_with_zero(value: u128) -> bool {
    let (high, low) = ((value >> 64) as u64, value as u64);
    low.is_multiple_of(2) && (high % 5 + low % 5).is_multiple_of(5)
}

/// Drops the last digits of a number, and compares them with a half.
fn divide_by_ten(value: u128, times: u32) -> (u128, Ordering) {
    match 10u128.checked_pow(times) {
        Some(unit) => {
            let kept = value / unit;
            (kept, (value - kept * unit).cmp(&(unit / 2)))
        }
        None => (0, Ordering::Less),
    }
}

impl Number {
    pub const ZERO: Number = Number {
        coefficient: 0,
        exponent: 0,
        negative: false,
    };
    const ONE: Number = Number {
        coefficient: 1,
        exponent: 0,
        negative: false,
    };

    /// The coefficients of two whole numbers below 2^64. Most numbers in
    /// programs are, and what they give needs no rescaling and hardly any
    /// rounding.
    #[inline]
    fn small(self, other: Number) -> Option<(u64, u64)> {
        if self.exponent | other.exponent != 0 {
            return None;
        }
        let a = u64::try_from(self.coefficient).ok()?;
        Some((a, u64::try_from(other.coefficient).ok()?))
    }

    /// A whole number with less than 34 digits.
    #[inline]
    fn whole(negative: bool, coefficient: u128) -> Number {
        Number {
            coefficient,
            exponent: 0,
            negative: negative && coefficient != 0,
        }
    }

    /// Rounds an exact value to a canonical number.
    fn from_exact(negative: bool, mut coefficient: u128, mut exponent: i32) -> Result<Number> {
        let excess = digit_count(coefficient).saturating_sub(DIGITS);
        if excess > 0 {
            let (kept, half) = divide_by_ten(coefficient, excess);
            let round_up = match half {
                Ordering::Greater => true,
                Ordering::Equal => kept % 2 == 1,
                Ordering::Less => false,
            };
            coefficient = kept + u128::from(round_up);
            exponent += excess as i32;
            if coefficient == COEFFICIENT_LIMIT {
                coefficient /= 10;
                exponent += 1;
            }
        }
        if coefficient == 0 {
            return Ok(Number::ZERO);
        }
        let magnitude = exponent + digit_count(coefficient) as i32 - 1;
        if magnitude > MAX_MAGNITUDE {
            return Err(NumberError::TooLarge);
        }
        if magnitude < MIN_MAGNITUDE {
            return Ok(Number::ZERO);
        }
        while exponent < 0 && ends_with_zero(coefficient) {
            coefficient /= 10;
            exponent += 1;
        }
        if exponent > 0 {
            let room = (DIGITS - digit_count(coefficient)).min(exponent as u32);
            coefficient *= 10u128.pow(room);
            exponent -= room as i32;
        }
        Ok(Number {
            coefficient,
            exponent: exponent as i16,
            negative,
        })
    }

    /// A number with this many decimals, at most 34.
    pub fn from_decimal(digits: u64, decimals: i32) -> Number {
        Number::from_exact(false, digits.into(), -decimals).expect("it is far from too large")
    }

    /// Rounds an exact big value. With `more`, the true value is slightly
    /// larger; the value must then have over 34 digits already.
    fn from_big(negative: bool, value: UBig, exponent: i32, more: bool) -> Result<Number> {
        if let (false, Ok(small)) = (more, u128::try_from(&value)) {
            return Number::from_exact(negative, small, exponent);
        }
        // Keep a few extra digits, and fold everything below them into one
        // last digit, so that ties stay ties and nothing else becomes one.
        let excess = value
            .ilog(&UBig::from(10u8))
            .saturating_sub(DIGITS as usize + 1);
        let unit = UBig::from(10u8).pow(excess);
        let (kept, dropped) = (&value / &unit, &value % &unit);
        let sticky = more || dropped != UBig::ZERO;
        let kept = u128::try_from(kept).expect("36 digits fit in 128 bits");
        Number::from_exact(
            negative,
            kept * 10 + u128::from(sticky),
            exponent + excess as i32 - 1,
        )
    }

    fn magnitude(self) -> i32 {
        i32::from(self.exponent) + digit_count(self.coefficient) as i32 - 1
    }

    /// The number as a position in an array. `None` if it isn't whole; past
    /// any array if it is negative or too big.
    pub fn to_index(self) -> Option<usize> {
        if !self.is_whole() {
            return None;
        }
        let index = 10_u128
            .checked_pow(self.exponent as u32)
            .and_then(|scale| self.coefficient.checked_mul(scale))
            .filter(|_| !self.negative)
            .and_then(|index| usize::try_from(index).ok());
        Some(index.unwrap_or(usize::MAX))
    }

    pub fn is_zero(self) -> bool {
        self.coefficient == 0
    }

    /// A canonical number has a negative exponent only if it needs one.
    pub fn is_whole(self) -> bool {
        self.exponent >= 0
    }

    /// Both coefficients at the smaller of the two exponents, if they fit.
    fn aligned(self, other: Number) -> Option<(u128, u128, i32)> {
        let (a, b) = (i32::from(self.exponent), i32::from(other.exponent));
        let exponent = a.min(b);
        Some((
            scale_up(self.coefficient, a - exponent)?,
            scale_up(other.coefficient, b - exponent)?,
            exponent,
        ))
    }

    #[inline]
    pub fn checked_add(self, other: Number) -> Result<Number> {
        let Some((a, b)) = self.small(other) else {
            return self.add_exactly(other);
        };
        Ok(if self.negative == other.negative {
            Number::whole(self.negative, u128::from(a) + u128::from(b))
        } else {
            let negative = if a >= b {
                self.negative
            } else {
                other.negative
            };
            Number::whole(negative, a.abs_diff(b).into())
        })
    }

    fn add_exactly(self, other: Number) -> Result<Number> {
        if self.is_zero() {
            return Ok(other);
        }
        if other.is_zero() {
            return Ok(self);
        }
        if let Some((a, b, exponent)) = self.aligned(other) {
            if self.negative == other.negative {
                if let Some(sum) = a.checked_add(b) {
                    return Number::from_exact(self.negative, sum, exponent);
                }
            } else {
                let negative = if a >= b {
                    self.negative
                } else {
                    other.negative
                };
                return Number::from_exact(negative, a.abs_diff(b), exponent);
            }
        }
        let (large, small) = if self.magnitude() >= other.magnitude() {
            (self, other)
        } else {
            (other, self)
        };
        // A number this much smaller only matters for which way to round.
        const FAR: i32 = 80;
        let small_exponent = if large.magnitude() - small.magnitude() > FAR {
            i32::from(large.exponent) - FAR
        } else {
            i32::from(small.exponent)
        };
        let small_coefficient = if small_exponent == i32::from(small.exponent) {
            small.coefficient
        } else {
            1
        };
        let exponent = small_exponent.min(large.exponent.into());
        let signed = |value: u128, from: i32, negative: bool| {
            let value = IBig::from(value) * IBig::from(10).pow((from - exponent) as usize);
            if negative { -value } else { value }
        };
        let sum = signed(large.coefficient, large.exponent.into(), large.negative)
            + signed(small_coefficient, small_exponent, small.negative);
        let (sign, sum) = sum.into_parts();
        Number::from_big(sign.into(), sum, exponent, false)
    }

    pub fn checked_sub(self, other: Number) -> Result<Number> {
        self.checked_add(-other)
    }

    pub fn checked_mul(self, other: Number) -> Result<Number> {
        let negative = self.negative != other.negative;
        if let Some((a, b)) = self.small(other) {
            let product = u128::from(a) * u128::from(b);
            if product < COEFFICIENT_LIMIT {
                return Ok(Number::whole(negative, product));
            }
        }
        let exponent = i32::from(self.exponent) + i32::from(other.exponent);
        if let Some(product) = self.coefficient.checked_mul(other.coefficient) {
            return Number::from_exact(negative, product, exponent);
        }
        let product = UBig::from(self.coefficient) * UBig::from(other.coefficient);
        Number::from_big(negative, product, exponent, false)
    }

    pub fn checked_div(self, other: Number) -> Result<Number> {
        if other.is_zero() {
            return Err(NumberError::DivisionByZero);
        }
        let negative = self.negative != other.negative;
        if let Some((a, b)) = self.small(other)
            && a % b == 0
        {
            return Ok(Number::whole(negative, (a / b).into()));
        }
        let exponent = i32::from(self.exponent) - i32::from(other.exponent);
        if self.coefficient.is_multiple_of(other.coefficient) {
            return Number::from_exact(negative, self.coefficient / other.coefficient, exponent);
        }
        if let Ok(divisor) = u64::try_from(other.coefficient) {
            return self.divide_by_small(divisor, negative, exponent);
        }
        // Enough extra digits for the quotient to have more than 34.
        let extra = 2 * DIGITS as usize + 2;
        let dividend = UBig::from(self.coefficient) * UBig::from(10u8).pow(extra);
        let divisor = UBig::from(other.coefficient);
        let (quotient, remainder) = (&dividend / &divisor, &dividend % &divisor);
        Number::from_big(
            negative,
            quotient,
            exponent - extra as i32,
            remainder != UBig::ZERO,
        )
    }

    /// Long division, with up to 19 digits in each step. A remainder below 2^64
    /// times 10^19 fits in 128 bits.
    fn divide_by_small(self, divisor: u64, negative: bool, mut exponent: i32) -> Result<Number> {
        // So many digits leave room for one more below them.
        const MOST: u32 = 37;
        let divisor = u128::from(divisor);
        let mut quotient = self.coefficient / divisor;
        let mut remainder = self.coefficient - quotient * divisor;
        while remainder != 0 {
            let digits = digit_count(quotient);
            if digits > DIGITS + 1 {
                // The last digit says that there is more, as in `from_big`.
                return Number::from_exact(negative, quotient * 10 + 1, exponent - 1);
            }
            let step = (MOST - digits).min(19);
            let unit = 10u128.pow(step);
            let next = remainder * unit;
            quotient = quotient * unit + next / divisor;
            remainder = next % divisor;
            exponent -= step as i32;
        }
        Number::from_exact(negative, quotient, exponent)
    }

    /// The remainder has the sign of `self` and is always exact.
    pub fn checked_rem(self, other: Number) -> Result<Number> {
        if other.is_zero() {
            return Err(NumberError::DivisionByZero);
        }
        if let Some((a, b)) = self.small(other) {
            return Ok(Number::whole(self.negative, (a % b).into()));
        }
        if let Some((a, b, exponent)) = self.aligned(other) {
            return Number::from_exact(self.negative, a % b, exponent);
        }
        let (a, b) = (i32::from(self.exponent), i32::from(other.exponent));
        let exponent = a.min(b);
        let scaled = |value: u128, from: i32| {
            UBig::from(value) * UBig::from(10u8).pow((from - exponent) as usize)
        };
        let remainder = scaled(self.coefficient, a) % scaled(other.coefficient, b);
        Number::from_big(self.negative, remainder, exponent, false)
    }

    pub fn checked_pow(self, power: Number) -> Result<Number> {
        if power.is_zero() || self == Number::ONE {
            return Ok(Number::ONE);
        }
        if self.is_zero() {
            return if power.negative {
                Err(NumberError::DivisionByZero)
            } else {
                Ok(Number::ZERO)
            };
        }
        if self.negative && !power.is_whole() {
            return Err(NumberError::Undefined);
        }
        let absolute = self.abs();
        if absolute != Number::ONE {
            // Settle results far out of range without computing them.
            let magnitude = absolute.log10_estimate() * power.to_f64();
            if magnitude > f64::from(MAX_MAGNITUDE) + 10.0 {
                return Err(NumberError::TooLarge);
            }
            if magnitude < f64::from(MIN_MAGNITUDE) - 10.0 {
                return Ok(Number::ZERO);
            }
        }
        let negative = self.negative && power.exponent == 0 && power.coefficient % 2 == 1;
        if absolute == Number::ONE {
            return Ok(if negative { -absolute } else { absolute });
        }
        match absolute.exact_power(power) {
            Some((value, exponent, more)) => Number::from_big(negative, value, exponent, more),
            None => absolute.approximate_power(power, negative),
        }
    }

    /// A whole power small enough to compute exactly, in `from_big`'s form.
    fn exact_power(self, power: Number) -> Option<(UBig, i32, bool)> {
        const MAX_DIGITS: usize = 2000;
        let (mut base, mut exponent) = (self.coefficient, i32::from(self.exponent));
        while base.is_multiple_of(10) {
            base /= 10;
            exponent += 1;
        }
        let times = usize::try_from(power.coefficient).ok()?;
        let digits = times.checked_mul(digit_count(base) as usize)?;
        if power.exponent != 0 || digits > MAX_DIGITS {
            return None;
        }
        let value = UBig::from(base).pow(times);
        let exponent = exponent * times as i32;
        if !power.negative {
            return Some((value, exponent, false));
        }
        let extra = digits + DIGITS as usize + 2;
        let one = UBig::from(10u8).pow(extra);
        let (quotient, remainder) = (&one / &value, &one % &value);
        Some((quotient, -exponent - extra as i32, remainder != UBig::ZERO))
    }

    /// `exp(power × ln(self))`.
    fn approximate_power(self, power: Number, negative: bool) -> Result<Number> {
        Number::from_approximations(negative, |precision| {
            let context = Context::<HalfEven>::new(precision + 10);
            let log = self.ln(&context)?;
            let coefficient = IBig::from(power.coefficient) * log.significand();
            let argument = Repr::<10>::new(
                if power.negative {
                    -coefficient
                } else {
                    coefficient
                },
                log.exponent() + isize::from(power.exponent),
            );
            let result = context
                .exp(&argument, None)
                .map_err(|_| NumberError::Undefined)?
                .value();
            let (_, digits) = result.repr().significand().clone().into_parts();
            Ok((digits, result.repr().exponent()))
        })
    }

    /// The natural logarithm of a positive number.
    fn ln(self, context: &Context<HalfEven>) -> Result<Repr<10>> {
        let value = Repr::<10>::new(self.coefficient.into(), self.exponent.into());
        let log = context.ln(&value, None);
        Ok(log.map_err(|_| NumberError::Undefined)?.value().into_repr())
    }

    /// The logarithm of this number in the given base.
    pub fn log(self, base: Number) -> Result<Number> {
        let is_positive = |n: Number| !n.negative && !n.is_zero();
        if !is_positive(self) || !is_positive(base) || base == Number::ONE {
            return Err(NumberError::Undefined);
        }
        if self == Number::ONE {
            return Ok(Number::ZERO);
        }
        let negative = (self < Number::ONE) != (base < Number::ONE);
        Number::from_approximations(negative, |precision| {
            let context = Context::<HalfEven>::new(precision + 10);
            let (log, base_log) = (self.ln(&context)?, base.ln(&context)?);
            // Both have about as many digits.
            let extra = 2 * precision;
            let (_, dividend) = log.significand().clone().into_parts();
            let (_, divisor) = base_log.significand().clone().into_parts();
            let quotient = dividend * UBig::from(10u8).pow(extra) / divisor;
            Ok((
                quotient,
                log.exponent() - base_log.exponent() - extra as isize,
            ))
        })
    }

    /// Rounds a value known only approximately. `compute` gives its digits and
    /// exponent, with an error well below the last of the digits it is asked
    /// for.
    fn from_approximations(
        negative: bool,
        compute: impl Fn(usize) -> Result<(UBig, isize)>,
    ) -> Result<Number> {
        // More digits are needed only when the result is too close to halfway
        // between two numbers. If it still is with the most digits, it's an
        // exact tie: 111111111111^2 raised to 1.5, for example.
        const MOST_DIGITS: usize = 400;
        for precision in [60, 120, MOST_DIGITS] {
            let (digits, exponent) = compute(precision)?;
            let exponent = i32::try_from(exponent).map_err(|_| NumberError::Undefined)?;

            // Bring the value to exactly `precision` digits: 34 and a tail.
            let length = digits.ilog(&UBig::from(10u8)) + 1;
            let shift = precision as i32 - length as i32;
            let scale = UBig::from(10u8).pow(shift.unsigned_abs() as usize);
            let value = if shift >= 0 {
                digits * scale
            } else {
                digits / scale
            };
            let exponent = exponent - shift;
            let tail_length = precision - DIGITS as usize;
            let half = UBig::from(5u8) * UBig::from(10u8).pow(tail_length - 1);
            let tail = IBig::from(&value % (&half * UBig::from(2u8)));
            let (_, distance) = (tail - IBig::from(half.clone())).into_parts();
            if distance > UBig::from(100u8) {
                return Number::from_big(negative, value, exponent, false);
            }
            if precision == MOST_DIGITS {
                let kept = u128::try_from(value / (half * UBig::from(2u8)))
                    .expect("34 digits fit in 128 bits");
                return Number::from_exact(
                    negative,
                    kept * 10 + 5,
                    exponent + tail_length as i32 - 1,
                );
            }
        }
        unreachable!("the last precision always returns")
    }

    pub fn sqrt(self) -> Result<Number> {
        if self.is_zero() {
            return Ok(self);
        }
        if self.negative {
            return Err(NumberError::Undefined);
        }
        // Enough extra digits for the root to have more than 34, and an even
        // exponent.
        let extra = 2 * DIGITS as i32 + 4 + i32::from(self.exponent).rem_euclid(2);
        let square = UBig::from(self.coefficient) * UBig::from(10u8).pow(extra as usize);
        let (root, remainder) = square.sqrt_rem();
        let exponent = (i32::from(self.exponent) - extra) / 2;
        Number::from_big(false, root, exponent, remainder != UBig::ZERO)
    }

    pub fn abs(self) -> Number {
        Number {
            negative: false,
            ..self
        }
    }

    pub fn floor(self) -> Number {
        self.round_with(|negative, _| negative)
    }

    pub fn ceil(self) -> Number {
        self.round_with(|negative, _| !negative)
    }

    /// Halves go away from zero.
    pub fn round(self) -> Number {
        self.round_with(|_, half| half != Ordering::Less)
    }

    /// Drops the fraction. If there is one, `away` tells whether to go to the
    /// next whole number away from zero, given the sign, and how the fraction
    /// compares with a half.
    fn round_with(self, away: impl Fn(bool, Ordering) -> bool) -> Number {
        if self.is_whole() {
            return self;
        }
        let places = u32::from(self.exponent.unsigned_abs());
        let (whole, half) = divide_by_ten(self.coefficient, places);
        Number {
            // Still below 10^34, because some digits are gone.
            coefficient: whole + u128::from(away(self.negative, half)),
            exponent: 0,
            negative: self.negative,
        }
        .without_negative_zero()
    }

    fn without_negative_zero(self) -> Number {
        Number {
            negative: self.negative && !self.is_zero(),
            ..self
        }
    }

    /// The digits with a fixed number of decimals, rounded half to even, and
    /// whether there is a minus before them.
    pub fn to_fixed(self, decimals: usize) -> (bool, String) {
        let exponent = i32::from(self.exponent);
        let excess = -exponent - decimals as i32;
        let mut digits = if excess > 0 {
            let (kept, half) = divide_by_ten(self.coefficient, excess as u32);
            let round_up = match half {
                Ordering::Greater => true,
                Ordering::Equal => kept % 2 == 1,
                Ordering::Less => false,
            };
            (kept + u128::from(round_up)).to_string()
        } else {
            let zeros = if self.is_zero() { 0 } else { -excess as usize };
            self.coefficient.to_string() + &"0".repeat(zeros)
        };
        let negative = self.negative && digits.bytes().any(|b| b != b'0');
        if decimals > 0 {
            digits = format!("{digits:0>width$}", width = decimals + 1);
            digits.insert(digits.len() - decimals, '.');
        }
        (negative, digits)
    }

    /// A whole number of at most 34 digits.
    pub fn to_integer(self) -> Option<i128> {
        if self.exponent != 0 {
            return None;
        }
        let value = self.coefficient as i128;
        Some(if self.negative { -value } else { value })
    }

    /// The product without its fraction, if it isn't huge.
    pub fn times_truncated(self, factor: u64) -> Option<i128> {
        if self.magnitude() > DIGITS as i32 {
            return None;
        }
        let product = UBig::from(self.coefficient) * UBig::from(factor);
        let scale = UBig::from(10u8).pow(self.exponent.unsigned_abs().into());
        let product = if self.exponent < 0 {
            product / scale
        } else {
            product * scale
        };
        let value = i128::try_from(product).ok()?;
        Some(if self.negative { -value } else { value })
    }

    fn to_f64(self) -> f64 {
        let value = self.coefficient as f64 * 10f64.powi(self.exponent.into());
        if self.negative { -value } else { value }
    }

    /// `log10` of a positive number, accurate even next to 1.
    fn log10_estimate(self) -> f64 {
        match self.checked_sub(Number::ONE) {
            Ok(offset) if offset.magnitude() < -1 => {
                offset.to_f64().ln_1p() / std::f64::consts::LN_10
            }
            _ => (self.coefficient as f64).log10() + f64::from(self.exponent),
        }
    }

    /// Reads a number that a program gets as text: `12`, `-0.5`, `+1.5E40`.
    /// Digits that don't fit are rounded. `None` if it isn't a number, and an
    /// error if it is too large.
    pub fn from_text(text: &str) -> Option<Result<Number>> {
        let (negative, digits) = match text.strip_prefix(['-', '+']) {
            Some(rest) => (text.starts_with('-'), rest),
            None => (false, text),
        };
        let (mantissa, exponent) = match digits.split_once(['e', 'E']) {
            Some((mantissa, exponent)) => (mantissa, exponent),
            None => (digits, "0"),
        };
        let (whole, fraction) = mantissa.split_once('.').unwrap_or((mantissa, ""));
        let is_digits = |s: &str| s.bytes().all(|b| b.is_ascii_digit());
        let power = exponent.strip_prefix(['-', '+']).unwrap_or(exponent);
        if whole.len() + fraction.len() == 0
            || !is_digits(whole)
            || !is_digits(fraction)
            || power.is_empty()
            || !is_digits(power)
        {
            return None;
        }
        let digits = format!("{whole}{fraction}");
        let significant = digits.trim_start_matches('0');
        if significant.is_empty() {
            return Some(Ok(Number::ZERO));
        }
        // The power of ten of the first digit decides whether it is in range.
        let power = match exponent.parse::<i64>() {
            Ok(power) => power,
            Err(_) if exponent.starts_with('-') => return Some(Ok(Number::ZERO)),
            Err(_) => return Some(Err(NumberError::TooLarge)),
        };
        let last = power.saturating_sub(fraction.len() as i64);
        let first = last.saturating_add(significant.len() as i64 - 1);
        if first > i64::from(MAX_MAGNITUDE) {
            return Some(Err(NumberError::TooLarge));
        }
        if first < i64::from(MIN_MAGNITUDE) - 1 {
            return Some(Ok(Number::ZERO));
        }
        // Past the first digits, all that matters is whether there are others.
        let kept = &significant[..significant.len().min(DIGITS as usize + 2)];
        let dropped = &significant[kept.len()..];
        let more = dropped.bytes().any(|b| b != b'0');
        let coefficient: u128 = kept.parse().ok()?;
        let exponent = first as i32 - kept.len() as i32 + 1;
        Some(Number::from_exact(
            negative,
            coefficient * 10 + u128::from(more),
            exponent - 1,
        ))
    }

    /// Reads `digits[.digits][e[+-]digits]` with an optional leading `-`.
    /// Returns `None` if the text is malformed, out of range, or has more
    /// digits than a number can hold.
    pub fn parse(text: &str) -> Option<Number> {
        let (negative, text) = match text.strip_prefix('-') {
            Some(rest) => (true, rest),
            None => (false, text),
        };
        let (mantissa, exponent) = match text.split_once('e') {
            Some((mantissa, exponent)) => (mantissa, exponent.parse::<i32>().ok()?),
            None => (text, 0),
        };
        let (whole, fraction) = mantissa.split_once('.').unwrap_or((mantissa, "0"));
        let all_digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
        if !all_digits(whole) || !all_digits(fraction) || exponent.abs() > 100_000 {
            return None;
        }
        let fraction = fraction.trim_end_matches('0');
        let digits = format!("{whole}{fraction}");
        let significant = digits.trim_start_matches('0');
        let trimmed = significant.trim_end_matches('0');
        if trimmed.len() > DIGITS as usize || fraction.len() > 100_000 || whole.len() > 100_000 {
            return None;
        }
        if trimmed.is_empty() {
            return Some(Number::ZERO);
        }
        let dropped = (significant.len() - trimmed.len()) as i32;
        let exponent = exponent - fraction.len() as i32 + dropped;
        Number::from_exact(negative, trimmed.parse().ok()?, exponent).ok()
    }
}

impl From<i128> for Number {
    fn from(value: i128) -> Number {
        Number::from_exact(value < 0, value.unsigned_abs(), 0)
            .expect("the range of i128 is far smaller")
    }
}

impl From<usize> for Number {
    fn from(count: usize) -> Number {
        // Any count has fewer than 34 digits, so this is canonical.
        Number {
            coefficient: count as u128,
            ..Number::ZERO
        }
    }
}

impl Neg for Number {
    type Output = Number;

    fn neg(self) -> Number {
        Number {
            negative: !self.negative && !self.is_zero(),
            ..self
        }
    }
}

impl Ord for Number {
    fn cmp(&self, other: &Number) -> Ordering {
        let size = |n: &Number| {
            if n.is_zero() {
                // Below every other magnitude.
                (i32::MIN, 0)
            } else {
                let coefficient = n.coefficient * 10u128.pow(DIGITS - digit_count(n.coefficient));
                (n.magnitude(), coefficient)
            }
        };
        match (self.negative, other.negative) {
            (false, true) => Ordering::Greater,
            (true, false) => Ordering::Less,
            (false, false) if self.exponent == other.exponent => {
                self.coefficient.cmp(&other.coefficient)
            }
            (false, false) => size(self).cmp(&size(other)),
            (true, true) => size(other).cmp(&size(self)),
        }
    }
}

impl PartialOrd for Number {
    fn partial_cmp(&self, other: &Number) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl fmt::Display for Number {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.is_zero() {
            return f.write_str("0");
        }
        if self.negative {
            f.write_str("-")?;
        }
        if self.exponent == 0
            && let Ok(whole) = u64::try_from(self.coefficient)
        {
            return write!(f, "{whole}");
        }
        let digits = self.coefficient.to_string();
        let magnitude = self.magnitude();
        if !PLAIN_MAGNITUDES.contains(&magnitude) {
            let digits = digits.trim_end_matches('0');
            let (first, rest) = digits.split_at(1);
            let point = if rest.is_empty() { "" } else { "." };
            return write!(f, "{first}{point}{rest}e{magnitude}");
        }
        // The canonical exponent is never positive for a plain magnitude.
        let decimals = usize::from(self.exponent.unsigned_abs());
        if decimals == 0 {
            f.write_str(&digits)
        } else if digits.len() > decimals {
            let (whole, fraction) = digits.split_at(digits.len() - decimals);
            write!(f, "{whole}.{fraction}")
        } else {
            write!(f, "0.{digits:0>decimals$}")
        }
    }
}

impl fmt::Debug for Number {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(self, f)
    }
}
