-- +goose Up

-- 模型、接入配置和存储结构取自 Java B1.1.0.0.8，并同步工作流关联与提供商标识。

CREATE TABLE `afv_api_config` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  `name` varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '配置名称',
  `platform` varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '平台标识：deepseek/dashscope/openai_compatible/ollama/anthropic/vertex_ai',
  `text_protocol` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '文本模型默认请求协议',
  `image_protocol` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '图片模型默认请求协议',
  `video_protocol` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '视频模型默认请求协议',
  `api_type` int DEFAULT NULL COMMENT 'API类型：1-文本对话 2-图片生成 3-视频生成',
  `api_url` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'API接口地址',
  `auto_append_v1_path` tinyint NOT NULL DEFAULT '1' COMMENT 'OpenAI兼容请求是否自动补充/v1路径',
  `proxy_type` varchar(16) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '出站代理类型：none/http/socks5',
  `proxy_host` varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '出站代理主机',
  `proxy_port` int DEFAULT NULL COMMENT '出站代理端口',
  `proxy_username` varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '出站代理认证用户名',
  `proxy_password` varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '出站代理认证密码',
  `api_key` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'API密钥',
  `app_id` varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '应用ID（部分平台需要）',
  `app_secret` text CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci COMMENT '应用密钥/服务账号 JSON Key（部分平台需要，如 Vertex AI Service Account）',
  `model_id` bigint DEFAULT NULL COMMENT '关联模型ID',
  `status` int NOT NULL DEFAULT '1' COMMENT '状态：0-禁用 1-启用',
  `remark` varchar(1024) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '备注说明',
  `deleted` tinyint NOT NULL DEFAULT '0' COMMENT '逻辑删除标志',
  `create_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '创建时间',
  `update_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP COMMENT '更新时间',
  PRIMARY KEY (`id`) USING BTREE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci ROW_FORMAT=DYNAMIC COMMENT='API配置表';

CREATE TABLE `afv_ai_model` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  `name` varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '模型显示名称',
  `code` varchar(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '模型代码标识（如 deepseek-chat、qwen-vl-max）',
  `model_protocol` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '模型协议标识',
  `capability_preset_code` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '模型能力预设代码；NULL 表示自定义能力配置',
  `model_type` int NOT NULL COMMENT '模型类型：1-文本对话 2-图片生成 3-视频生成',
  `icon` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '模型图标URL',
  `description` varchar(1024) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '模型描述说明',
  `sort` int DEFAULT '0' COMMENT '排列顺序',
  `status` int NOT NULL DEFAULT '1' COMMENT '状态：0-禁用 1-启用',
  `config` text CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci COMMENT '模型特定配置JSON（temperature、top_p等）',
  `default_model` tinyint DEFAULT '0' COMMENT '是否为默认模型',
  `max_concurrency` int DEFAULT '5' COMMENT '最大并发请求数',
  `api_config_id` bigint DEFAULT NULL COMMENT '关联API配置ID',
  `support_vision` tinyint DEFAULT '0' COMMENT '是否支持视觉理解（传图片）',
  `multimodal_input_types` json NOT NULL COMMENT '支持的多模态输入类型：image/video/audio/file',
  `multimodal_input_transports` json NOT NULL COMMENT '各输入类型支持的传输方式：url/base64',
  `support_reasoning` tinyint DEFAULT '0' COMMENT '是否支持深度思考（reasoning）',
  `reasoning_effort_levels` json NOT NULL COMMENT '思考等级列表，按能力从高到低排序',
  `context_window` int DEFAULT NULL COMMENT '上下文窗口大小（token数）',
  `deleted` tinyint NOT NULL DEFAULT '0' COMMENT '逻辑删除标志',
  `deleted_id` bigint NOT NULL DEFAULT '0' COMMENT '逻辑删除隔离标识，0-未删除，删除后为记录ID',
  `create_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '创建时间',
  `update_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP COMMENT '更新时间',
  PRIMARY KEY (`id`) USING BTREE,
  UNIQUE KEY `uk_api_config_code` (`api_config_id`,`code`,`deleted_id`) USING BTREE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci ROW_FORMAT=DYNAMIC COMMENT='AI模型表';

CREATE TABLE `afv_storage_config` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  `name` varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '配置名称',
  `type` varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '存储类型：local / aliyun_oss / tencent_cos / s3',
  `provider` varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'S3兼容厂商：generic_s3/aliyun_oss/tencent_cos/qiniu_kodo/ctyun_zos/minio',
  `endpoint` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'OSS 端点地址',
  `bucket_name` varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'OSS 存储桶名称',
  `access_key` varchar(256) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'OSS Access Key',
  `secret_key` varchar(256) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'OSS Secret Key',
  `region` varchar(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '区域',
  `base_path` varchar(256) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '存储根路径（本地为磁盘路径，OSS 为 key 前缀）',
  `custom_domain` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '自定义域名（CDN 域名等）',
  `options` json DEFAULT NULL COMMENT '厂商扩展配置JSON',
  `is_default` tinyint NOT NULL DEFAULT '0' COMMENT '是否为默认存储配置',
  `status` int NOT NULL DEFAULT '1' COMMENT '状态：0-禁用 1-启用',
  `remark` varchar(1024) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '备注',
  `deleted` tinyint NOT NULL DEFAULT '0' COMMENT '逻辑删除标志',
  `create_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '创建时间',
  `update_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP COMMENT '更新时间',
  PRIMARY KEY (`id`) USING BTREE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci ROW_FORMAT=DYNAMIC COMMENT='存储配置表';

ALTER TABLE `afv_ai_model`
  ADD COLUMN `comfyui_workflow_id` bigint DEFAULT NULL COMMENT '关联的 ComfyUI 工作流标识' AFTER `api_config_id`,
  ADD KEY `idx_ai_model_comfyui_workflow` (`comfyui_workflow_id`);

ALTER TABLE afv_api_config
    ADD COLUMN provider_id VARCHAR(64) NULL COMMENT '内置提供商标识，空值表示自定义接入',
    ADD COLUMN provider_setup_key CHAR(64) NULL COMMENT '快速配置请求的用户隔离幂等标识',
    ADD COLUMN provider_setup_hash CHAR(64) NULL COMMENT '首次快速配置请求摘要',
    ADD UNIQUE KEY uk_api_config_provider_setup (provider_setup_key);

-- +goose Down

DROP TABLE afv_storage_config;

DROP TABLE afv_ai_model;

DROP TABLE afv_api_config;
