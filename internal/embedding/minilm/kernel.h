#pragma once
#include <stdint.h>

enum { RC_SCALAR, RC_DOT, RC_AVX2, RC_VNNI };

#if defined(__x86_64__) && ((defined(__GNUC__) && __GNUC__ >= 9) || \
                            (defined(__clang_major__) && __clang_major__ >= 9))
#define RC_HAVE_VNNI 1
#else
#define RC_HAVE_VNNI 0
#endif

void rc_quantize(int kernel, int tokens, int width, const float *x, signed char *dst, float *scales);

void rc_linear(int kernel, int tokens, int outputs, int inputs,
               const signed char *x, const unsigned char *weights, const int32_t *offset,
               const float *xs, const float *ws, const float *bias, float *dst);

void rc_attention(int tokens, int width, const float *q, const float *k,
                  const float *v, float *dst);

void rc_norm(int rows, int width, float *x, const float *residual,
             const float *scale, const float *bias);

void rc_gelu(int kernel, int n, float *dst, const float *table, int resolution);

void rc_layer(int kernel, int n, int dim, int inner,
              float *hidden, float *tmp, float *expanded, signed char *quant, float *xscales,
              const unsigned char *q_w, const int32_t *q_off, const float *q_s, const float *q_b,
              const unsigned char *k_w, const int32_t *k_off, const float *k_s, const float *k_b,
              const unsigned char *v_w, const int32_t *v_off, const float *v_s, const float *v_b,
              const unsigned char *p_w, const int32_t *p_off, const float *p_s, const float *p_b,
              const float *attn_s, const float *attn_b,
              const unsigned char *up_w, const int32_t *up_off, const float *up_s, const float *up_b,
              const unsigned char *dn_w, const int32_t *dn_off, const float *dn_s, const float *dn_b,
              const float *out_s, const float *out_b,
              const float *gelu_table, int gelu_res);
