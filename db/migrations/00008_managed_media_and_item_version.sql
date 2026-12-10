-- +goose Up
CREATE TABLE `afv_media_resource` (
  `id` char(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '不可变媒体资源标识',
  `project_id` bigint DEFAULT NULL COMMENT '所属项目编号，独立素材为空',
  `owner_type` tinyint NOT NULL COMMENT '所有者类型：一为用户，二为团队',
  `owner_id` bigint NOT NULL COMMENT '所有者编号',
  `created_by` bigint NOT NULL COMMENT '经过认证的创建用户编号',
  `actor_team_id` bigint DEFAULT NULL COMMENT '创建时固定的团队作用域',
  `request_id` varchar(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '创建用户作用域内的幂等键',
  `request_hash` char(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '内容及来源作用域摘要',
  `media_kind` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '媒体类别',
  `mime_type` varchar(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '经内容检测的媒体类型',
  `original_name` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '安全处理后的原始文件名',
  `byte_size` bigint NOT NULL COMMENT '明文内容字节数',
  `content_hash` char(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '明文内容校验摘要',
  `width` int DEFAULT NULL COMMENT '画面宽度',
  `height` int DEFAULT NULL COMMENT '画面高度',
  `duration_ms` bigint DEFAULT NULL COMMENT '持续时间毫秒数',
  `has_audio` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否包含音轨',
  `state` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '登记状态',
  `version` int NOT NULL DEFAULT '0' COMMENT '资源元数据版本',
  `blob_id` char(36) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL COMMENT '已完成或正在接收的密文对象标识',
  `ingest_epoch` bigint NOT NULL DEFAULT '1' COMMENT '接收者隔离代数',
  `lease_until` datetime(6) DEFAULT NULL COMMENT '本轮接收租约到期时间',
  `last_error` varchar(512) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '可向用户显示的接收失败原因',
  `origin` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '可信操作来源',
  `agent_run_id` varchar(64) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL COMMENT '发起操作的智能体运行标识',
  `tool_call_id` varchar(128) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL COMMENT '发起操作的工具调用标识',
  `canvas_id` char(36) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL COMMENT '发起操作的画布标识',
  `created_at` datetime(6) NOT NULL COMMENT '创建时间',
  `updated_at` datetime(6) NOT NULL COMMENT '最近状态变更时间',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_media_request` (`created_by`,`request_id`),
  KEY `idx_media_project` (`project_id`,`created_at`,`id`),
  KEY `idx_media_owner` (`owner_type`,`owner_id`,`created_at`,`id`),
  KEY `idx_media_ingest` (`state`,`lease_until`),
  KEY `idx_media_resource_blob` (`blob_id`,`state`),
  CONSTRAINT `ck_media_dimensions` CHECK ((((`width` is null) and (`height` is null)) or ((`width` > 0) and (`height` > 0)))),
  CONSTRAINT `ck_media_duration` CHECK (((`duration_ms` is null) or (`duration_ms` > 0))),
  CONSTRAINT `ck_media_kind` CHECK ((`media_kind` in ('IMAGE','VIDEO','AUDIO','TEXT','DOCUMENT'))),
  CONSTRAINT `ck_media_owner` CHECK (((`owner_type` in (1,2)) and (`owner_id` > 0) and (`created_by` > 0))),
  CONSTRAINT `ck_media_size` CHECK (((`byte_size` > 0) and (`version` >= 0) and (`ingest_epoch` > 0))),
  CONSTRAINT `ck_media_state` CHECK ((`state` in ('STAGING','READY','FAILED','DELETED')))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='经授权登记的不可变媒体资源';

CREATE TABLE `afv_media_blob` (
  `id` char(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '每轮接收独立的密文对象标识',
  `resource_id` char(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '对应媒体资源标识',
  `ingest_epoch` bigint NOT NULL COMMENT '所属接收代数',
  `storage_config_id` bigint NOT NULL COMMENT '实际使用的存储配置编号',
  `backend` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '已固定的存储后端',
  `object_key` varchar(512) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '密文对象相对位置，不可作为明文地址',
  `keyset_bytes` blob NOT NULL COMMENT '服务端密钥派生材料，禁止接口返回或日志输出',
  `stored_bytes` bigint DEFAULT NULL COMMENT '写入完成后的密文字节数',
  `state` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL COMMENT '对象接收与保留状态',
  `created_at` datetime(6) NOT NULL COMMENT '预留时间',
  `orphaned_at` datetime(6) DEFAULT NULL COMMENT '确认接收失败或被新接收代数替代的时间',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_media_blob_attempt` (`resource_id`,`ingest_epoch`),
  KEY `idx_media_blob_storage` (`storage_config_id`,`state`),
  KEY `idx_media_blob_orphan` (`state`,`orphaned_at`,`id`),
  CONSTRAINT `fk_media_blob_resource` FOREIGN KEY (`resource_id`) REFERENCES `afv_media_resource` (`id`),
  CONSTRAINT `ck_media_blob_backend` CHECK ((`backend` in ('local','s3'))),
  CONSTRAINT `ck_media_blob_state` CHECK ((`state` in ('STAGING','READY','ORPHAN','PURGED')))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='托管媒体私有密文与服务器密钥，禁止向客户端投影';

ALTER TABLE afv_image_item ADD COLUMN version INT NOT NULL DEFAULT 0 COMMENT '生成图片条目的内容版本';

-- +goose Down
ALTER TABLE afv_image_item DROP COLUMN version;
DROP TABLE afv_media_blob;
DROP TABLE afv_media_resource;
