// DexLang String Methods Runtime
// Built-in methods on string values: len, contains, startsWith, endsWith,
// indexOf, toLower, toUpper, trim, split, substring, replace, charAt.

#include <ctype.h>

// Searches by length rather than with strstr, which stops at the first NUL: a
// string holding an uploaded image or any other binary must be searched whole.
static const char* dex_str_find(const char* hay, size_t hay_len, const char* needle, size_t needle_len) {
    if (needle_len == 0) return hay;
    if (needle_len > hay_len) return NULL;
    const char* last = hay + (hay_len - needle_len);
    const char* p = hay;
    while (p <= last) {
        p = (const char*)memchr(p, (unsigned char)needle[0], (size_t)(last - p) + 1);
        if (!p) return NULL;
        if (memcmp(p, needle, needle_len) == 0) return p;
        p++;
    }
    return NULL;
}

static int dex_str_len(DexString* s) {
    return (int)s->len;
}

static _Bool dex_str_contains(DexString* s, DexString* sub) {
    if (sub->len == 0) return 1;
    if (sub->len > s->len) return 0;
    return dex_str_find(s->data, s->len, sub->data, sub->len) != NULL;
}

static _Bool dex_str_startsWith(DexString* s, DexString* prefix) {
    if (prefix->len > s->len) return 0;
    return memcmp(s->data, prefix->data, prefix->len) == 0;
}

static _Bool dex_str_endsWith(DexString* s, DexString* suffix) {
    if (suffix->len > s->len) return 0;
    return memcmp(s->data + s->len - suffix->len, suffix->data, suffix->len) == 0;
}

static int dex_str_indexOf(DexString* s, DexString* sub) {
    if (sub->len == 0) return 0;
    if (sub->len > s->len) return -1;
    const char* found = dex_str_find(s->data, s->len, sub->data, sub->len);
    if (!found) return -1;
    return (int)(found - s->data);
}

static DexString* dex_str_toLower(DexString* s) {
    DexString* result = dex_string_new(s->data, s->len);
    for (size_t i = 0; i < result->len; i++) {
        result->data[i] = (char)tolower((unsigned char)result->data[i]);
    }
    return result;
}

static DexString* dex_str_toUpper(DexString* s) {
    DexString* result = dex_string_new(s->data, s->len);
    for (size_t i = 0; i < result->len; i++) {
        result->data[i] = (char)toupper((unsigned char)result->data[i]);
    }
    return result;
}

static DexString* dex_str_trim(DexString* s) {
    const char* start = s->data;
    const char* end = s->data + s->len;
    while (start < end && isspace((unsigned char)*start)) start++;
    while (end > start && isspace((unsigned char)*(end - 1))) end--;
    return dex_string_new(start, (size_t)(end - start));
}

static DexArrayString* dex_str_split(DexString* s, DexString* delim) {
    DexArrayString* result = dex_array_string_new();
    if (delim->len == 0) {
        // Split into individual characters
        for (size_t i = 0; i < s->len; i++) {
            DexString* ch = dex_string_new(s->data + i, 1);
            dex_array_string_push(result, ch);
            dex_release(ch);
        }
        return result;
    }
    const char* p = s->data;
    const char* end = s->data + s->len;
    while (p <= end) {
        const char* found = dex_str_find(p, (size_t)(end - p), delim->data, delim->len);
        if (!found) {
            DexString* part = dex_string_new(p, (size_t)(end - p));
            dex_array_string_push(result, part);
            dex_release(part);
            break;
        }
        DexString* part = dex_string_new(p, (size_t)(found - p));
        dex_array_string_push(result, part);
        dex_release(part);
        p = found + delim->len;
    }
    return result;
}

static DexString* dex_str_substring(DexString* s, int start, int end) {
    if (start < 0) start = 0;
    if (end > (int)s->len) end = (int)s->len;
    if (start >= end) return dex_string_new("", 0);
    return dex_string_new(s->data + start, (size_t)(end - start));
}

static DexString* dex_str_replace(DexString* s, DexString* old, DexString* new_str) {
    if (old->len == 0) return dex_string_new(s->data, s->len);
    // Count occurrences for precise allocation
    int count = 0;
    const char* p = s->data;
    const char* s_end = s->data + s->len;
    while ((p = dex_str_find(p, (size_t)(s_end - p), old->data, old->len)) != NULL) {
        count++;
        p += old->len;
    }
    if (count == 0) return dex_string_new(s->data, s->len);
    size_t new_len = s->len + (size_t)count * (new_str->len - old->len);
    DexString* result = (DexString*)dex_obj_alloc(sizeof(DexString) + new_len + 1, dex_string_destroy);
    result->len = new_len;
    char* dst = result->data;
    p = s->data;
    while (1) {
        const char* found = dex_str_find(p, (size_t)(s_end - p), old->data, old->len);
        if (!found) {
            size_t remaining = (size_t)(s->data + s->len - p);
            memcpy(dst, p, remaining);
            dst += remaining;
            break;
        }
        size_t chunk = (size_t)(found - p);
        memcpy(dst, p, chunk);
        dst += chunk;
        memcpy(dst, new_str->data, new_str->len);
        dst += new_str->len;
        p = found + old->len;
    }
    result->data[new_len] = '\0';
    return result;
}

static unsigned char dex_str_charAt(DexString* s, int index) {
    if (index < 0 || index >= (int)s->len) {
        dex_panic("charAt index out of bounds");
    }
    return (unsigned char)s->data[index];
}

static _Bool dex_str_isAlphanumeric(DexString* s) {
    if (s->len == 0) return 0;
    for (size_t i = 0; i < s->len; i++) {
        if (!isalnum((unsigned char)s->data[i])) return 0;
    }
    return 1;
}

static _Bool dex_str_isAlpha(DexString* s) {
    if (s->len == 0) return 0;
    for (size_t i = 0; i < s->len; i++) {
        if (!isalpha((unsigned char)s->data[i])) return 0;
    }
    return 1;
}

static _Bool dex_str_isDigit(DexString* s) {
    if (s->len == 0) return 0;
    for (size_t i = 0; i < s->len; i++) {
        if (!isdigit((unsigned char)s->data[i])) return 0;
    }
    return 1;
}

static _Bool dex_str_isNumeric(DexString* s) {
    if (s->len == 0) return 0;
    for (size_t i = 0; i < s->len; i++) {
        unsigned char c = (unsigned char)s->data[i];
        if (!isdigit(c) && c != '.') return 0;
    }
    return 1;
}

static _Bool dex_str_isWhitespace(DexString* s) {
    if (s->len == 0) return 0;
    for (size_t i = 0; i < s->len; i++) {
        if (!isspace((unsigned char)s->data[i])) return 0;
    }
    return 1;
}

static _Bool dex_str_isEmpty(DexString* s) {
    return s->len == 0;
}

static _Bool dex_str_containsUppercase(DexString* s) {
    for (size_t i = 0; i < s->len; i++) {
        if (isupper((unsigned char)s->data[i])) return 1;
    }
    return 0;
}

static _Bool dex_str_containsLowercase(DexString* s) {
    for (size_t i = 0; i < s->len; i++) {
        if (islower((unsigned char)s->data[i])) return 1;
    }
    return 0;
}

static _Bool dex_str_containsDigit(DexString* s) {
    for (size_t i = 0; i < s->len; i++) {
        if (isdigit((unsigned char)s->data[i])) return 1;
    }
    return 0;
}
