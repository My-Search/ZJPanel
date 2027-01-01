/* lua-nginx-module 0.10.26 cannot call read_body on a lengthless H2
 * stream. Use the core buffered reader before access_by_lua. Do not set
 * Content-Length, consume the stream twice, or change upstream framing. */
#include <ngx_config.h>
#include <ngx_core.h>
#include <ngx_http.h>

typedef struct {
    ngx_http_complex_value_t *policy;
} zjp_conf_t;

static ngx_int_t zjp_init(ngx_conf_t *cf);
static void *zjp_create(ngx_conf_t *cf);
static char *zjp_merge(ngx_conf_t *cf, void *parent, void *child);

static ngx_command_t zjp_commands[] = {
    /* edge-waf.inc 可被站点配置 include 在 server 或 location（也允许由
     * server 级配置继承到 location），因此指令本身必须同时接受两层上下文。 */
    { ngx_string("zjp_waf_preread"),
      NGX_HTTP_SRV_CONF|NGX_HTTP_LOC_CONF|NGX_CONF_TAKE1,
      ngx_http_set_complex_value_slot, NGX_HTTP_LOC_CONF_OFFSET,
      offsetof(zjp_conf_t, policy), NULL },
    ngx_null_command
};

static ngx_http_module_t zjp_ctx = {
    NULL, zjp_init, NULL, NULL, NULL, NULL, zjp_create, zjp_merge
};

ngx_module_t ngx_http_zjp_body_module = {
    NGX_MODULE_V1, &zjp_ctx, zjp_commands, NGX_HTTP_MODULE,
    NULL, NULL, NULL, NULL, NULL, NULL, NULL, NGX_MODULE_V1_PADDING
};

static void *zjp_create(ngx_conf_t *cf)
{
    zjp_conf_t *conf = ngx_pcalloc(cf->pool, sizeof(zjp_conf_t));
    if (conf != NULL) {
        conf->policy = NGX_CONF_UNSET_PTR;
    }
    return conf;
}

static char *zjp_merge(ngx_conf_t *cf, void *parent, void *child)
{
    zjp_conf_t *prev = parent;
    zjp_conf_t *conf = child;

    ngx_conf_merge_ptr_value(conf->policy, prev->policy, NGX_CONF_UNSET_PTR);
    return NGX_CONF_OK;
}

static void zjp_ready(ngx_http_request_t *r)
{
    r->preserve_body = 1;
    r->write_event_handler = ngx_http_core_run_phases;
    ngx_http_core_run_phases(r);
}

static ngx_int_t zjp_preread(ngx_http_request_t *r)
{
    ngx_int_t rc;
    ngx_str_t policy;
    zjp_conf_t *conf;

    /* Nginx marks H2 streams without END_STREAM or a declared length
     * as chunked internally. A header-only request needs no read. */
    if (r != r->main || !r->stream || !r->headers_in.chunked || r->request_body) {
        return NGX_DECLINED;
    }
    conf = ngx_http_get_module_loc_conf(r, ngx_http_zjp_body_module);
    if (conf->policy == NGX_CONF_UNSET_PTR) {
        return NGX_DECLINED;
    }
    if (ngx_http_complex_value(r, conf->policy, &policy) != NGX_OK) {
        return NGX_HTTP_INTERNAL_SERVER_ERROR;
    }
    if (policy.len >= 4 && ngx_strncmp(policy.data, "off:", 4) == 0) {
        return NGX_DECLINED;
    }
    /* Lua opens a spilled body by name. Keep that name until pool cleanup,
     * without overriding an explicit client_body_in_file_only policy. */
    if (!r->request_body_in_persistent_file) {
        r->request_body_in_persistent_file = 1;
        r->request_body_in_clean_file = 1;
    }
    rc = ngx_http_read_client_request_body(r, zjp_ready);
    if (rc >= NGX_HTTP_SPECIAL_RESPONSE) {
        return rc;
    }
    ngx_http_finalize_request(r, NGX_DONE);
    return NGX_DONE;
}

static ngx_int_t zjp_init(ngx_conf_t *cf)
{
    ngx_http_core_main_conf_t *cmcf;
    ngx_http_handler_pt *handler;

    cmcf = ngx_http_conf_get_module_main_conf(cf, ngx_http_core_module);
    handler = ngx_array_push(&cmcf->phases[NGX_HTTP_ACCESS_PHASE].handlers);
    if (handler == NULL) {
        return NGX_ERROR;
    }
    *handler = zjp_preread;
    return NGX_OK;
}
