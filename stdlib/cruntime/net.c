/* Identity outside green builds, where green.c defines them first. */
#ifndef DEX_G_BLOCKING
#define DEX_G_BLOCKING(call) (call)
#endif
#ifndef DEX_G_MAYBLOCK
#define DEX_G_MAYBLOCK(call) (call)
#endif
#include <string.h>
#include <sys/types.h>
#include <sys/socket.h>
#include <netdb.h>
#include <arpa/inet.h>
#include <netinet/in.h>

/* Guarded as os.args is: the array runtime is emitted only for a program that
 * uses arrays. An IPv4-mapped IPv6 address is reported as the IPv4 address it
 * carries, so a caller checking ranges sees one spelling for one machine. */
#ifdef DEX_HAVE_ARRAYS
static DexArrayString* dex_net_resolve(const char* host) {
    DexArrayString* out = dex_array_string_new();
    if (!host || host[0] == '\0') return out;

    struct addrinfo hints;
    memset(&hints, 0, sizeof(hints));
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;

    struct addrinfo* found = NULL;
    if (DEX_G_BLOCKING(getaddrinfo(host, NULL, &hints, &found)) != 0) return out;

    char seen[16][INET6_ADDRSTRLEN];
    int count = 0;
    for (struct addrinfo* a = found; a && count < 16; a = a->ai_next) {
        char text[INET6_ADDRSTRLEN];
        text[0] = '\0';
        if (a->ai_family == AF_INET) {
            inet_ntop(AF_INET, &((struct sockaddr_in*)a->ai_addr)->sin_addr, text, sizeof(text));
        } else if (a->ai_family == AF_INET6) {
            struct in6_addr* v6 = &((struct sockaddr_in6*)a->ai_addr)->sin6_addr;
            if (IN6_IS_ADDR_V4MAPPED(v6)) {
                inet_ntop(AF_INET, &v6->s6_addr[12], text, sizeof(text));
            } else {
                inet_ntop(AF_INET6, v6, text, sizeof(text));
            }
        }
        if (text[0] == '\0') continue;

        int dup = 0;
        for (int i = 0; i < count; i++) {
            if (strcmp(seen[i], text) == 0) { dup = 1; break; }
        }
        if (dup) continue;

        memcpy(seen[count++], text, sizeof(text));
        DexString* s = dex_string_new(text, strlen(text));
        dex_array_string_push(out, s);
        dex_release(s);
    }

    freeaddrinfo(found);
    return out;
}
#endif
