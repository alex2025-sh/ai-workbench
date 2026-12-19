-- 插件网关的通用表：所有插件共用，接入新业务不加表。

CREATE TABLE `plugin_object` (
  `id`              bigint unsigned NOT NULL AUTO_INCREMENT,
  `plugin_key`      varchar(64)  NOT NULL,
  `plugin_version`  varchar(32)  NOT NULL COMMENT '创建时锁定',
  `object_type`     varchar(32)  NOT NULL COMMENT 'gift_request ...',
  `object_id`       varchar(128) NOT NULL COMMENT '申请单号或外部单号',
  `owner_id`        varchar(64)  NOT NULL DEFAULT '' COMMENT '申请人',
  `phase`           smallint     NOT NULL COMMENT '平台统一阶段',
  `status`          varchar(32)  NOT NULL COMMENT '插件自己的状态',
  `revision`        bigint       NOT NULL DEFAULT 1 COMMENT '表单内容版本',
  `version`         bigint       NOT NULL DEFAULT 1 COMMENT '每次变化加一',
  `external_id`     varchar(128) NOT NULL DEFAULT '' COMMENT '外部系统单号，如 job_id',
  `origin_task_id`  bigint unsigned NOT NULL DEFAULT 0 COMMENT '从哪个任务发起',
  `flow_task_id`    bigint unsigned NOT NULL DEFAULT 0 COMMENT '审批任务',
  `data`            json         NOT NULL COMMENT '当前表单、只读参数、审批意见与执行结果',
  `next_sync_at`    datetime(3)  NULL COMMENT '下次由后台处理（建单或查询结果）的时间，NULL = 不需要',
  `sync_attempts`   int          NOT NULL DEFAULT 0 COMMENT '连续失败次数，用于退避',
  `last_error`      varchar(512) NOT NULL DEFAULT '',
  `created_at`      datetime(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`      datetime(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_object` (`plugin_key`, `object_type`, `object_id`),
  KEY `idx_owner` (`owner_id`, `plugin_key`, `id`),
  KEY `idx_origin` (`origin_task_id`),
  KEY `idx_flow` (`flow_task_id`),
  KEY `idx_sync` (`next_sync_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='插件单据';

CREATE TABLE `plugin_object_revision` (
  `id`          bigint unsigned NOT NULL AUTO_INCREMENT,
  `object_pk`   bigint unsigned NOT NULL COMMENT 'plugin_object.id',
  `revision`    bigint       NOT NULL,
  `form`        json         NOT NULL COMMENT '完整表单',
  `editor_id`   varchar(64)  NOT NULL,
  `note`        varchar(512) NOT NULL DEFAULT '',
  `created_at`  datetime(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_object_revision` (`object_pk`, `revision`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='单据内容版本（只追加）';

CREATE TABLE `plugin_invocation` (
  `id`          bigint unsigned NOT NULL AUTO_INCREMENT,
  `idem_key`    varchar(128) NOT NULL,
  `action`      varchar(96)  NOT NULL COMMENT 'gift.submit',
  `actor_id`    varchar(64)  NOT NULL,
  `task_id`     bigint unsigned NOT NULL DEFAULT 0,
  `object_pk`   bigint unsigned NOT NULL DEFAULT 0,
  `input_hash`  varchar(64)  NOT NULL COMMENT '同一幂等键内容不同则拒绝',
  `result`      smallint     NOT NULL DEFAULT 0 COMMENT '1 完成 / 2 已受理 / 3 拒绝',
  `message`     varchar(512) NOT NULL DEFAULT '',
  `created_at`  datetime(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at`  datetime(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_idem_key` (`idem_key`),
  KEY `idx_object` (`object_pk`, `id`),
  KEY `idx_actor` (`actor_id`, `object_pk`),
  KEY `idx_task` (`task_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='插件动作调用记录';
