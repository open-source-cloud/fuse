-- A customer's database on the engine's own MySQL server, for the sql package tests. Its user can
-- see this database only, as SQL_ALLOWED_DATABASES requires.
CREATE DATABASE IF NOT EXISTS shop;
CREATE USER IF NOT EXISTS 'shop'@'%' IDENTIFIED BY 'shop-password';
GRANT ALL PRIVILEGES ON shop.* TO 'shop'@'%';
